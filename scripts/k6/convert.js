import { sleep } from 'k6';
import http from 'k6/http';
import exec from 'k6/execution';
import { b64decode } from 'k6/encoding';
import { Counter, Trend, Rate } from 'k6/metrics';
import { scenario, convert, syncConvert, previewPair, preview, upload, removeUpload } from './scenarios.js';

const { profile, workload, run, minutes, endpoint, key, inputs, wait, users,
        setupSeconds, teardownSeconds } = JSON.parse(open('/tmp/run.json'));
const url = 'http://127.0.0.1:8080';
const payloads = inputs.map(group => group.map(input => ({...input, body: b64decode(input.body)})));
const verified = new Counter('oc_verified'), admitted = new Counter('oc_admitted');
const success = new Rate('oc_success'), errors = new Counter('oc_errors');
const throttle = new Counter('oc_throttled'), latency = new Trend('oc_elapsed_ms');
const delivery = {direct: new Counter('oc_direct'), deferred: new Counter('oc_deferred')};
const timings = {cold: new Trend('oc_cold_ms'), repeat: new Trend('oc_repeat_ms'), warm: new Trend('oc_warm_ms')};
const busy = new Counter('oc_busy');
const binary = new Set(['sync', 'download', 'cold', 'repeat', 'warm', 'prime']);

export const options = {
    scenarios: { [profile]: scenario(profile, inputs.length, minutes, users) },
    tags: { workload, run },
    systemTags: ['name', 'method', 'status', 'scenario', 'expected_response'],
    summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
    thresholds: {oc_success: ['rate==1'], oc_verified: ['count>0'], oc_throttled: ['count==0']},
    maxRedirects: 0,
    ...(workload === 'warm' ? {
        setupTimeout: setupSeconds + 's', teardownTimeout: teardownSeconds + 's',
    } : {}),
};

function request(stage, path, input) {
    const headers = stage === 'download' ? {} : {Authorization: 'ApiKey ' + key};
    if (input) headers['Content-Type'] = input.mime;
    if (stage === 'upload') headers['X-Octoconv-Filename'] = encodeURIComponent(input.name);
    const method = stage === 'remove' ? 'DELETE' : input ? 'POST' : 'GET';
    const response = http.request(method, url + path, input ? input.body : null, {
        headers, tags: {name: stage}, timeout: stage === 'sync' ? (25 + wait) + 's' : '25s',
        responseType: binary.has(stage) ? 'binary' : 'text',
    });
    if (response.status === 429) {
        let reason = 'other';
        try {
            const code = response.json('code');
            if (['intake_busy', 'rate_limited', 'quota_exceeded'].includes(code)) reason = code;
        } catch (_) { /* Some proxies return an empty body. */ }
        if (reason === 'intake_busy') busy.add(1);
        throttle.add(1, {stage, reason});
    }
    return response;
}

function measure(stage, ms, operation) {
    timings[stage].add(ms, {operation});
}

// Preload once per run, shared by every VU. Only file references pass
// through setup data. No credentials or artifact URLs go into the report.
export function setup() {
    if (workload !== 'warm') return null;
    const files = [];
    try {
        for (const [input] of payloads) {
            const file = upload(input, request);
            if (!file) throw new Error('Library upload failed');
            files.push(file);
            if (preview(file, 'prime', request, sleep, () => {})) throw new Error('Preview unavailable');
        }
        return files;
    } catch (e) {
        for (const file of files) removeUpload(file, request);
        throw e;
    }
}

export function teardown(files) {
    if (workload !== 'warm') return;
    // Every run has a dedicated client. More jobs than originals means
    // the working set was evicted, expired or rendered more than once.
    let valid = false;
    try {
        const response = request('history', '/v1/jobs?limit=' + (files.length + 1));
        if (response.status === 200) {
            const page = response.json();
            valid = page.jobs.length === files.length && !page.next_cursor &&
                page.jobs.every(job => job.status === 'done');
        }
    } finally {
        for (const file of files) if (!removeUpload(file, request)) valid = false;
    }
    if (!valid) {
        errors.add(1, {stage: 'teardown'});
        success.add(false);
    }
}

export default function (files) {
    const index = exec.scenario.iterationInTest;
    const group = payloads[index % payloads.length];
    const input = group[Math.floor(index / payloads.length) % group.length];
    const start = Date.now();
    let failure;
    try {
        if (workload === 'sync') {
            failure = syncConvert(input, endpoint, wait, request, sleep, () => admitted.add(1),
                mode => delivery[mode].add(1));
        } else if (workload === 'previews') {
            failure = previewPair(input, request, sleep, measure);
        } else if (workload === 'warm') {
            failure = preview(files[index % files.length], 'warm', request, sleep, measure);
        } else {
            failure = convert(input, endpoint, request, sleep, () => admitted.add(1));
        }
    } catch (_) { failure = 'response'; }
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
    if (profile === 'load') summary.users = users;
    if (summary.throttled) summary.intake_busy = get('oc_busy').count || 0;
    if (workload === 'sync') Object.assign(summary, {
        wait, direct: get('oc_direct').count || 0, deferred: get('oc_deferred').count || 0,
    });
    if (workload === 'previews') Object.assign(summary, {
        cold_ms: get('oc_cold_ms'), repeat_ms: get('oc_repeat_ms'),
    });
    if (workload === 'warm') summary.warm_ms = get('oc_warm_ms');
    return {stdout: JSON.stringify(summary) + '\n'};
}
