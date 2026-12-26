// 검색, 대시보드, 탐지 지연을 HTTP API로 재고 README의 목표를 넘기면 실패한다. 실행 방법은 docs/PERFORMANCE.md에 있다.
import http from 'k6/http';
import exec from 'k6/execution';
import { sleep } from 'k6';
import { Counter, Gauge, Rate, Trend } from 'k6/metrics';

const url = (__ENV.URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const mode = __ENV.MODE;
const duration = Number(__ENV.DURATION || 480); // 초
const vus = Number(__ENV.VUS || 3);
const detections = Number(__ENV.DETECTIONS || 8);
// off면 시간과 처리량을 판정하지 않는다. 작은 데이터로 스크립트가 동작하는지만 볼 때 쓴다.
const judge = __ENV.TARGETS !== 'off';

// API가 DB에서 함께 실행하는 검색과 대시보드의 수다. 넘기면 성능이 아니라 429를 재게 된다.
const maxVUs = 3;
// past는 최근 하루와 겹치지 않는 구간이다. 적재한 기간이 29일이라 30일에는 과거 구간이 없다.
const ranges = {
  '1d-now': { days: 1 },
  '1d-past': { days: 1, past: true },
  '7d-now': { days: 7 },
  '7d-past': { days: 7, past: true },
  '30d-now': { days: 30 },
};
const minSamples = 50; // 이보다 적으면 p95가 요청 두세 개로 정해진다.
const loadedDays = 29; // 적재한 이벤트가 퍼진 기간
const minute = 60 * 1000;
const day = 24 * 60 * minute;
const detectionLimit = 45; // 초. 목표 30초를 넘긴 값도 잰다.

const busy = new Counter('busy'); // 429
const failed = new Counter('failed'); // 그 밖의 실패
const found = new Rate('found'); // 이벤트가 1건 이상 나온 검색과 대시보드
const samples = new Counter('samples'); // 끝까지 잰 횟수
const ingestRate = new Gauge('ingest_rate'); // 겹친 부하에서 초당 저장한 이벤트
const detectionDelay = new Trend('detection_delay', true); // 수집 시각부터 Alert의 created_at까지
const detectionSeen = new Trend('detection_seen', true); // 보내기 전부터 Alert를 볼 때까지. k6의 시계만 쓴다.

const pick = (list) => list[Math.floor(Math.random() * list.length)];
const int = (from, to) => from + Math.floor(Math.random() * (to - from + 1));
const user = () => `user${String(int(0, 1999)).padStart(4, '0')}`;
const external = () => `${pick(['192.0.2', '198.51.100', '203.0.113'])}.${int(1, 254)}`;
const workstation = () => `10.20.${int(0, 7)}.${int(1, 250)}`;
const server = () => `10.20.250.${int(1, 50)}`;

// cmd/generator가 만드는 값이다. 하루로 좁혀도 결과가 있다.
const queries = {
  field: {
    username: () => `username=${user()}`,
    workstation: () => `src_ip=${workstation()} action=allowed`,
    external: () => `src_ip=${external()} action=blocked`,
    server: () => `category=network dst_ip=${server()} severity>=2`,
    host: () => `host=app-${int(11, 30)} action=failure`,
    bastion: () => `source_type=auth severity>=3 host=bastion-0${int(1, 3)}`,
  },
  word: {
    failed: () => 'failed password',
    failed_user: () => `"failed password for ${user()}"`,
    port: () => `"port ${pick([22, 445, 3389, 8080])}"`,
    connection: () => `"tcp connection from ${workstation()}"`,
    process: () => `"process started: ${pick(['browser', 'editor', 'mail', 'updater'])}.exe"`,
    malware: () => 'malware sample',
  },
};

const load = (fn, count) => ({ executor: 'constant-vus', exec: fn, vus: count, duration: `${duration}s` });
// k6는 maxDuration이 지나면 남은 횟수를 조용히 버리므로 가장 오래 걸리는 경우보다 길게 준다.
const once = (fn, iterations, seconds) => ({
  executor: 'per-vu-iterations', exec: fn, vus: 1, iterations, maxDuration: `${iterations * (seconds + 120)}s`,
});
const modes = {
  search: { scenarios: { search: load('search', vus) }, kinds: ['field', 'word'] },
  dashboard: { scenarios: { dashboard: load('dashboard', vus) }, kinds: ['dashboard'] },
  mixed: {
    scenarios: { search: load('search', vus - 1), dashboard: load('dashboard', 1), ingest: once('ingest', 1, duration) },
    kinds: ['field', 'word', 'dashboard'],
  },
  detection: { scenarios: { detection: once('detection', detections, detectionLimit) }, kinds: [] },
};
if (!modes[mode]) throw new Error(`MODE는 ${Object.keys(modes).join(', ')} 중 하나여야 합니다`);
if (!(vus >= (mode === 'mixed' ? 2 : 1) && vus <= maxVUs)) throw new Error(`VUS는 ${maxVUs} 이하여야 합니다. mixed는 2 이상입니다`);

export const options = {
  scenarios: modes[mode].scenarios,
  thresholds: thresholds(),
  summaryTrendStats: ['count', 'min', 'med', 'p(95)', 'max'],
};

function thresholds() {
  const limits = { busy: ['count==0'], failed: ['count==0'] };
  // 표본이 없는 Trend는 0이라 상한만 두면 통과한다.
  const atMost = (stat, limit) => (judge ? [`${stat}<=${limit}`, `${stat}>0`] : [`${stat}>0`]);
  // 느린 구간의 요청이 나머지에 묻히지 않게 구간마다 판정한다.
  const p95 = { field: 2000, word: 3000, dashboard: 2000 };
  for (const kind of modes[mode].kinds) {
    for (const range of Object.keys(ranges)) {
      limits[`http_req_duration{kind:${kind},range:${range}}`] = atMost('p(95)', p95[kind]);
      if (judge) limits[`samples{kind:${kind},range:${range}}`] = [`count>=${minSamples}`];
    }
    for (const name of Object.keys(queries[kind] || { dashboard: null })) {
      limits[`found{query:${name}}`] = [judge ? 'rate>0.99' : 'rate>0'];
    }
  }
  if (mode === 'mixed') limits.ingest_rate = [judge ? 'value>=5000' : 'value>0'];
  if (mode === 'detection') {
    limits.detection_delay = atMost('max', 30000);
    limits.detection_seen = atMost('max', 30000);
    limits['samples{kind:detection}'] = [`count==${detections}`];
  }
  return limits;
}

// setup이 돌려준 세션을 모든 시나리오가 함께 쓴다.
export function setup() {
  let res = http.get(`${url}/api/v1/health`);
  if (res.status !== 200) throw new Error(`API가 준비되지 않았습니다: HTTP ${res.status} ${res.error}`);
  res = http.post(`${url}/api/v1/login`, JSON.stringify({ username: __ENV.MINISIEM_USER, password: __ENV.MINISIEM_PASSWORD }), {
    headers: { 'Content-Type': 'application/json' },
  });
  if (res.status !== 200) throw new Error(`로그인하지 못했습니다. MINISIEM_USER와 MINISIEM_PASSWORD를 확인하세요: HTTP ${res.status} ${res.error}`);
  return { Cookie: `minisiem_session=${res.cookies.minisiem_session[0].value}` };
}

// period는 지금 끝나거나 적재한 기간 안의 과거에서 끝나는 구간이다. 대시보드가 양 끝을 분에 맞추므로 분 단위로 고른다.
function period({ days, past }) {
  let to = Math.ceil(Date.now() / minute) * minute;
  if (past) to -= int(24 * 60, (loadedDays - days) * 24 * 60) * minute;
  // 지금 끝나는 요청도 서로 다르게 시작을 한 시간 안에서 늦춘다.
  const from = to - days * day + int(0, 59) * minute;
  return { from: new Date(from).toISOString(), to: new Date(to).toISOString() };
}

// turn은 VU마다 다른 곳에서 시작해 조합을 차례로 고른다. 무작위로 고르면 표본이 적은 구간이 생긴다.
const turn = (list) => list[(exec.vu.iterationInScenario + exec.vu.idInTest) % list.length];
const searches = Object.keys(queries).flatMap((kind) => Object.keys(ranges).map((range) => ({ kind, range })));

// body는 성공한 응답의 JSON이다. 실패하면 429와 나머지를 나눠 세고 null을 준다.
function body(res) {
  let data = null;
  try {
    data = res.json();
  } catch (_) {
    // JSON이 아니면 아래에서 실패로 센다.
  }
  let code = null;
  if (res.status !== 200 || !data) code = (data && data.code) || res.error || 'JSON이 아닌 응답';
  // 대시보드와 Alert 상세는 일부를 읽지 못해도 200이다.
  else for (const part of [data.events, data.alerts, data.evidence]) if (part && part.error) code = part.error.code;
  if (code === null) return data;
  fail(`HTTP ${res.status} ${code}`, res.status === 429 || code === 'too_many_requests' ? busy : failed);
  return null;
}

function fail(reason, counter = failed) {
  counter.add(1);
  console.error(`${exec.scenario.name}: ${reason}`);
  sleep(1); // 서버가 멈췄을 때 실패만 쏟아내지 않는다.
}

export function search(session) {
  const { kind, range } = turn(searches);
  const query = pick(Object.keys(queries[kind]));
  const res = http.post(`${url}/api/v1/events/search`, JSON.stringify({ query: queries[kind][query](), ...period(ranges[range]) }), {
    headers: { ...session, 'Content-Type': 'application/json' },
    tags: { kind, range, name: 'search' },
  });
  const data = body(res);
  if (!data) return;
  found.add(data.total > 0, { query });
  samples.add(1, { kind, range });
}

export function dashboard(session) {
  const range = turn(Object.keys(ranges));
  const { from, to } = period(ranges[range]);
  const data = body(http.get(`${url}/api/v1/dashboard/summary?from=${from}&to=${to}`, {
    headers: session,
    tags: { kind: 'dashboard', range, name: 'dashboard' },
  }));
  if (!data) return;
  found.add(Boolean(data.events && data.events.total > 0), { query: 'dashboard' });
  samples.add(1, { kind: 'dashboard', range });
}

// ingest는 측정하는 동안 generator가 저장한 속도와 수집 요청의 실패를 API의 지표로 구한다.
export function ingest() {
  const before = ingestCounters();
  const start = Date.now();
  sleep(duration);
  const after = ingestCounters();
  const seconds = (Date.now() - start) / 1000;
  if (!before || !after) return;
  for (const name of Object.keys(after)) {
    const added = after[name] - (before[name] || 0);
    if (name === 'events stored') ingestRate.add(added / seconds);
    else if (name === 'requests too_many_requests') busy.add(added);
    else if (name === 'events rejected' || (name.startsWith('requests ') && name !== 'requests ok')) failed.add(added);
  }
}

function ingestCounters() {
  const res = http.get(`${url}/metrics`, { tags: { name: 'metrics' } });
  if (res.status !== 200) {
    fail(`/metrics HTTP ${res.status}`);
    return null;
  }
  const counters = {};
  for (const [, name, result, value] of res.body.matchAll(/^minisiem_ingest_(requests|events)_total\{result="(\w+)"\} (\S+)$/gm)) {
    counters[`${name} ${result}`] = Number(value);
  }
  return counters;
}

// detection은 기본 규칙에 걸리는 로그인 실패를 보내고 Alert가 생길 때까지 기다린다.
export function detection(session) {
  // 같은 IP는 10분 동안 새 Alert를 만들지 않으므로 매번 문서용 대역(RFC 3849)의 새 주소를 쓴다.
  const hex = () => int(0x1000, 0xffff).toString(16);
  const ip = `2001:db8::${hex()}:${hex()}`;
  const sent = Date.now();
  let events = '';
  for (let i = 0; i < 8; i++) {
    events += `${JSON.stringify({
      timestamp: new Date(sent - 10000).toISOString(), source_type: 'auth', source: 'k6', severity: 3,
      category: 'authentication', action: 'failure', message: 'failed password', src_ip: ip,
    })}\n`;
  }
  const stored = body(http.post(`${url}/api/v1/events/bulk`, events, {
    headers: { 'Content-Type': 'application/x-ndjson', Authorization: `Bearer ${__ENV.MINISIEM_INGEST_TOKEN}` },
  }));
  if (!stored) return;
  if (stored.accepted !== 8) {
    fail(`8건 중 ${stored.accepted}건만 저장됨`);
    return;
  }

  let alert;
  while (!alert) {
    if (Date.now() - sent > detectionLimit * 1000) {
      fail(`${detectionLimit}초 안에 Alert가 생기지 않음`);
      return;
    }
    sleep(0.5);
    const list = body(http.get(`${url}/api/v1/alerts?page_size=200`, { headers: session, tags: { name: 'alerts' } }));
    alert = list && list.items.find((item) => item.group_key === `src_ip=${ip}`);
  }
  detectionSeen.add(Date.now() - sent);

  const detail = body(http.get(`${url}/api/v1/alerts/${alert.id}`, { headers: session, tags: { name: 'alert' } }));
  if (!detail) return;
  if (!detail.evidence.events.length) {
    fail('Alert의 근거 이벤트가 없음');
    return;
  }
  detectionDelay.add(time(alert.created_at) - Math.min(...detail.evidence.events.map((event) => time(event.ingested_at))));
  samples.add(1, { kind: 'detection' });
  // 규칙의 실행 주기 15초 안에서 보내는 시점을 바꾼다.
  if (exec.scenario.iterationInTest < detections - 1) sleep(Math.random() * 15);
}

// time은 RFC 3339 시각을 밀리초로 바꾼다. 소수 자릿수가 달라 Date.parse에 그대로 넘기지 않는다.
function time(value) {
  const fraction = value.match(/\.\d+/);
  return Date.parse(`${value.slice(0, 19)}Z`) + (fraction ? Number(`0${fraction[0]}`) * 1000 : 0);
}
