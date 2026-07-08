package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

type Product struct {
	ID    int     `json:"id"`
	Name  string  `json:"name"`
	Price float64 `json:"price"`
}

var (
	db      *sql.DB
	rdb     *redis.Client
	sfGroup singleflight.Group
)

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// queryDatabase hits Postgres using the request-scoped context.
func queryDatabase(ctx context.Context, id string) (Product, error) {
	var p Product
	row := db.QueryRowContext(ctx, "SELECT id, name, price FROM products WHERE id = $1", id)
	err := row.Scan(&p.ID, &p.Name, &p.Price)
	return p, err
}

// recoverMiddleware catches handler panics and returns 500 instead of dropping the connection.
func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rv := recover(); rv != nil {
				log.Printf("panic recovered: %v", rv)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func productHandler(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/product/")
	if id == "" {
		http.Error(w, "id produk wajib diisi", http.StatusBadRequest)
		return
	}
	// Validate: must be a positive integer, max 10 digits.
	if _, err := strconv.Atoi(id); err != nil || len(id) > 10 {
		http.Error(w, "id tidak valid", http.StatusBadRequest)
		return
	}

	cacheKey := "product:" + id

	// 1. Cek Redis terlebih dahulu menggunakan request context.
	cached, err := rdb.Get(r.Context(), cacheKey).Result()
	if err == nil {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Source", "redis-cache")
		w.Write([]byte(cached))
		return
	}
	if !errors.Is(err, redis.Nil) {
		log.Printf("redis get error for key %s: %v", cacheKey, err)
	}

	// 2. Cache miss -> query Postgres via singleflight untuk mencegah thundering herd.
	// Singleflight menggunakan context independen agar satu request yang cancel
	// tidak membatalkan query yang sedang ditunggu goroutine lain.
	result, fetchErr, _ := sfGroup.Do(cacheKey, func() (interface{}, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		product, err := queryDatabase(ctx, id)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(product)
		if err != nil {
			return nil, err
		}
		// 3. Simpan ke Redis; log jika gagal tapi jangan gagalkan request.
		if setErr := rdb.Set(context.Background(), cacheKey, data, 60*time.Second).Err(); setErr != nil {
			log.Printf("redis set error for key %s: %v", cacheKey, setErr)
		}
		return data, nil
	})

	if fetchErr != nil {
		if errors.Is(fetchErr, sql.ErrNoRows) {
			http.Error(w, "produk tidak ditemukan", http.StatusNotFound)
		} else {
			log.Printf("db error for id %s: %v", id, fetchErr)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Source", "postgres")
	w.Write(result.([]byte))
}

func main() {
	dsn := getEnv("DATABASE_URL", "postgres://demo:demo@localhost:5432/redis_demo?sslmode=disable")
	redisAddr := getEnv("REDIS_ADDR", "localhost:6379")

	var err error
	db, err = sql.Open("pgx", dsn)
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(20)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(2 * time.Minute)

	if err := db.Ping(); err != nil {
		log.Fatalf("gagal konek ke postgres: %v", err)
	}

	rdb = redis.NewClient(&redis.Options{
		Addr:         redisAddr,
		PoolSize:     100,
		MinIdleConns: 10,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
	})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		log.Fatalf("gagal konek ke redis: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/product/", productHandler)

	srv := &http.Server{
		Addr:         ":8080",
		Handler:      recoverMiddleware(mux),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  30 * time.Second,
	}

	go func() {
		log.Println("server DENGAN redis jalan di :8080")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGTERM, syscall.SIGINT)
	<-quit
	log.Println("shutting down server...")

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Fatalf("server forced to shutdown: %v", err)
	}
	log.Println("server exited")
}
