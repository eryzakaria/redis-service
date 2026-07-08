import http from 'k6/http';
import { check, sleep } from 'k6';
import { Counter, Trend } from 'k6/metrics';

// custom metrics: nangkep dari mana sebenernya data itu dilayani
// (dari header X-Source yang dikirim server: "postgres" atau "redis-cache")
const cacheSource = new Counter('cache_source');
const responseTimeBySource = new Trend('response_time_by_source');

export const options = {
  scenarios: {
    tanpa_redis: {
      executor: 'constant-vus',
      vus: 1000,
      duration: '30s',
      exec: 'testTanpaRedis',
    },
    dengan_redis: {
      executor: 'constant-vus',
      vus: 1000,
      duration: '30s',
      startTime: '35s',
      exec: 'testDenganRedis',
    },
  },
  thresholds: {
    'http_req_duration{scenario:tanpa_redis}': ['p(95)<2000'],
    'http_req_duration{scenario:dengan_redis}': ['p(95)<2000'],
  },
};

function recordSource(res, scenario) {
  const source = res.headers['X-Source'] || 'unknown';
  cacheSource.add(1, { source, scenario });
  responseTimeBySource.add(res.timings.duration, { source, scenario });
}

export function testTanpaRedis() {
  const id = Math.floor(Math.random() * 1000) + 1;
  const res = http.get(`http://localhost:8081/product/${id}`);
  check(res, { 'status 200': (r) => r.status === 200 });
  recordSource(res, 'tanpa_redis');
  sleep(0.1);
}

export function testDenganRedis() {
  const id = Math.floor(Math.random() * 1000) + 1;
  const res = http.get(`http://localhost:8080/product/${id}`);
  check(res, { 'status 200': (r) => r.status === 200 });
  recordSource(res, 'dengan_redis');
  sleep(0.1);
}