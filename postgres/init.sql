CREATE TABLE IF NOT EXISTS products (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    price NUMERIC(12, 2) NOT NULL
);

INSERT INTO products (id, name, price)
SELECT gs, 'Produk ' || gs, (random() * 100000 + 10000)::numeric(12,2)
FROM generate_series(1, 1000) AS gs
ON CONFLICT (id) DO NOTHING;