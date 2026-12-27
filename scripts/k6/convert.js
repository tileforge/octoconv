import { sleep } from 'k6';
import http from 'k6/http';
import exec from 'k6/execution';
import { b64decode } from 'k6/encoding';
import { Counter, Trend, Rate } from 'k6/metrics';
import { scenario, convert } from './scenarios.js';

const { profile, workload, run, minutes, endpoint, key, inputs } = JSON.parse(open('/tmp/run.json'));
const url = 'http://127.0.0.1:8080';
const payloads = inputs.map(group => group.map(input => ({...input, body: b64decode(input.body)})));
const verified = new Counter('oc_verified'), admitted = new Counter('oc_admitted');
const success = new Rate('oc_success'), errors = new Counter('oc_errors');
const throttle = new Counter('oc_throttled'), latency = new Trend('oc_elapsed_ms');

export const options = {
    scenarios: { [profile]: scenario(profile, inputs.length, minutes) },
    tags: { workload, run },
    systemTags: ['name', 'method', 'status', 'scenario', 'expected_response'],
    summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
    thresholds: {oc_success: ['rate==1'], oc_verified: ['count>0'], oc_throttled: ['count==0']},
    maxRedirects: 0,
};

function request(stage, path, input) {
    const headers = stage === 'download' ? {} : {Authorization: 'ApiKey ' + key};
    if (input) headers['Content-Type'] = input.mime;
    const response = http.request(input ? 'POST' : 'GET', url + path, input ? input.body : null, {
        headers, tags: {name: stage}, timeout: '25s', responseType: stage === 'download' ? 'binary' : 'text',
    });
    if (response.status === 429) throttle.add(1, {stage});
    return response;
}

export default function () {
    const index = exec.scenario.iterationInTest;
    const group = payloads[index % payloads.length];
    const input = group[Math.floor(index / payloads.length) % group.length];
    const start = Date.now();
    let failure;
    try { failure = convert(input, endpoint, request, sleep, () => admitted.add(1)); }
    catch (_) { failure = 'response'; }
    success.add(!failure);
    if (failure) {
        errors.add(1, {stage: failure});
        sleep(1);
    } else {
        latency.add(Date.now() - start, {operation: input.kind});
        verified.add(1);
    }
}

export function handleSummary({metrics, state}) {
    const get = name => metrics[name]?.values ?? {};
    const summary = {
        profile, workload, run, seconds: state.testRunDurationMs / 1000,
        iterations: get('iterations').count, admitted: get('oc_admitted').count || 0,
        verified: get('oc_verified').count || 0, per_second: get('oc_verified').rate || 0,
        errors: get('oc_errors').count || 0, throttled: get('oc_throttled').count || 0,
        elapsed_ms: get('oc_elapsed_ms'), request_ms: get('http_req_duration'),
    };
    return {stdout: JSON.stringify(summary) + '\n'};
}
