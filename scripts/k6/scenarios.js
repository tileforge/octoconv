// Each VU holds at most one active job. Leave time for in-flight conversions.
export function scenario(profile, count, minutes, users = 4) {
    const end = { gracefulStop: '3m' };
    if (profile === 'smoke') {
        return { ...end, executor: 'shared-iterations', vus: 1, iterations: count, maxDuration: '8m' };
    }
    if (profile === 'load' || profile === 'soak') {
        return { ...end, executor: 'constant-vus', vus: users, duration: profile === 'load' ? '60s' : minutes + 'm' };
    }
    const stages = {
        stress: [[10, 2], [15, 2], [10, 4], [15, 4], [10, 8], [15, 8], [5, 1], [10, 1]],
        spike: [[15, 1], [1, 8], [13, 8], [1, 1], [30, 1]],
    };
    return {
        ...end, executor: 'ramping-vus', startVUs: 1, gracefulRampDown: '3m',
        stages: stages[profile].map(([seconds, target]) => ({duration: seconds + 's', target})),
    };
}

export function resultPath(link, endpoint, id) {
    const origin = 'https://' + endpoint;
    if (typeof link !== 'string' || !link.startsWith(origin + '/octoconv/results/' + id + '/')) return null;
    const path = link.slice(origin.length);
    // Keep the signed query byte-for-byte. No redirects, other hosts or API credentials.
    if (!/^\/octoconv\/results\/[a-f0-9-]{36}\/(accepted\/[a-f0-9-]{36}\/)?\d+-[a-zA-Z0-9._~%-]+\?[^#\s]+$/.test(path))
        return null;
    return /[?&]X-Amz-Signature=[a-f0-9]{64}(&|$)/.test(path) ? path : null;
}

export function looksValid(target, raw) {
    if (!raw || raw.byteLength < 32) return false;
    const b = new Uint8Array(raw);
    const starts = (...bytes) => bytes.every((v, i) => b[i] === v);
    switch (target) {
        case 'zip':
        case 'docx': return starts(80, 75, 3, 4);
        case 'jpg': return starts(255, 216, 255) && b[b.length-2] === 255 && b[b.length-1] === 217;
        case 'png': return starts(137, 80, 78, 71, 13, 10, 26, 10);
        case 'pdf': return starts(37, 80, 68, 70, 45);
        default: return false;
    }
}

function retryDelay(response, fallback = 60) {
    const raw = response.headers['Retry-After'];
    return /^\d+$/.test(raw) ? Math.max(1, Number(raw)) : fallback;
}

export function convert(input, endpoint, request, sleep, admitted) {
    const start = Date.now();
    const create = request('create', '/v1/jobs', input);
    if (create.status === 429) sleep(Math.min(60, retryDelay(create)));
    if (create.status !== 202) return 'create';
    admitted();
    const id = create.json('job_id');
    if (typeof id !== 'string' || !/^[0-9a-f-]{36}$/.test(id)) return 'job_id';
    return followJob(input, endpoint, request, sleep, id, start, 0.1);
}

function followJob(input, endpoint, request, sleep, id, start, delay) {
    while (Date.now() - start < 120000) {
        if (Date.now() - start + delay * 1000 >= 120000) return 'timeout';
        sleep(delay);
        const poll = request('poll', '/v1/jobs/' + id);
        if (poll.status === 429) {
            delay = retryDelay(poll);
            if (Date.now() - start + delay * 1000 >= 120000) return 'poll';
            continue;
        }
        if (poll.status !== 200) return 'poll';
        const job = poll.json();
        if (job.job_id !== id) return 'mismatch';
        if (job.status === 'failed' || job.status === 'canceled') return job.status;
        if (job.status === 'done') {
            const path = resultPath(job.download_url, endpoint, id);
            if (!path) return 'link';
            const download = request('download', path);
            if (download.status !== 200) return 'download';
            if (!looksValid(input.target, download.body)) return 'artifact';
            return null;
        }
        delay = Math.min(0.5, delay * 1.5);
    }
    return 'timeout';
}

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
function jobLocation(response) {
    const value = response.headers.Location || '';
    const prefix = '/v1/jobs/';
    const id = value.slice(prefix.length);
    return value.startsWith(prefix) && uuid.test(id) ? id : null;
}

// Both delivery paths start with a single POST. Never follow a supplied
// Location with credentials, even if it looks like a usable remote URL.
export function syncConvert(input, endpoint, wait, request, sleep, admitted, delivered) {
    const start = Date.now();
    const response = request('sync', '/v1/jobs/sync?wait=' + wait, input);
    if (response.status === 429) sleep(Math.min(60, retryDelay(response)));
    const id = jobLocation(response);
    if (id) admitted();
    if (response.status !== 200 && response.status !== 202) return 'sync';
    if (!id) return 'location';
    if (response.status === 200) {
        if (!wait || !/^attachment(?:;|$)/i.test(response.headers['Content-Disposition'] || '')) return 'attachment';
        if (!looksValid(input.target, response.body)) return 'artifact';
        delivered('direct');
        return null;
    }
    if (response.json('job_id') !== id) return 'mismatch';
    delivered('deferred');
    return followJob(input, endpoint, request, sleep, id, start, retryDelay(response, 1));
}

export function validPreview(format, width, raw) {
    if (!raw || raw.byteLength < 32) return false;
    const b = new Uint8Array(raw), v = new DataView(raw);
    if (format === 'png') {
        return looksValid('png', raw) && v.getUint32(12) === 0x49484452 &&
            v.getUint32(16) === width && v.getUint32(20) === width &&
            v.getUint32(raw.byteLength - 8) === 0x49454e44;
    }
    // Core produces lossless WebP. The VP8L header packs two 14-bit dimensions.
    if (format !== 'webp' || v.getUint32(0) !== 0x52494646 || v.getUint32(8) !== 0x57454250 ||
        v.getUint32(4, true) + 8 !== raw.byteLength || v.getUint32(12) !== 0x5650384c || b[20] !== 47) return false;
    const bits = v.getUint32(21, true);
    return (bits & 0x3fff) + 1 === width && ((bits >>> 14) & 0x3fff) + 1 === width;
}

export function upload(input, request) {
    const response = request('upload', '/v1/library/upload', input);
    if (response.status !== 201) return null;
    const file = response.json();
    if (typeof file?.id !== 'string' || !uuid.test(file.id) ||
        typeof file.version !== 'string' || !uuid.test(file.version) ||
        file.size_bytes !== input.body.byteLength) return null;
    return {id: file.id, version: file.version, kind: input.kind, target: input.target};
}

export function removeUpload(file, request) {
    return request('remove', '/v1/library/' + file.id + '?version=' + file.version).status === 204;
}

// A fresh file ID forces a miss in Core's preview cache. Worker caches
// (including the CAD geometry cache) remain in their normal state.
export function preview(file, stage, request, sleep, measure) {
    const width = 384;
    const path = '/v1/files/' + file.id + '/preview?width=' + width + '&format=' + file.target +
        '&wait=5' + (file.kind === 'cad' ? '&mode=technical' : '');
    const start = Date.now();
    let pending;
    let busy = 0;
    for (let attempt = 0; attempt < 12; attempt++) {
        const response = request(stage, path);
        if (response.status === 200) {
            if (response.headers['Content-Type'] !== 'image/' + file.target ||
                !validPreview(file.target, width, response.body)) return 'artifact';
            measure(stage, Date.now() - start, file.kind);
            return null;
        }
        if (response.status !== 202 && response.status !== 429) return stage;
        if (response.status === 202) {
            const id = jobLocation(response);
            if (!id || response.json('job_id') !== id || (pending && pending !== id)) return 'mismatch';
            pending = id;
        }
        // The gallery waits one second when the concurrency gate omits
        // Retry-After. A longer delay would hide contention in short runs.
        const delay = retryDelay(response, 1);
        if (response.status === 429 && ++busy > 2) return stage;
        if (delay > 30 || Date.now() - start + delay * 1000 >= 120000) return 'timeout';
        sleep(delay);
    }
    return 'timeout';
}

export function previewPair(input, request, sleep, measure) {
    const file = upload(input, request);
    if (!file) return 'upload';
    let failure;
    try {
        failure = preview(file, 'cold', request, sleep, measure) ||
            preview(file, 'repeat', request, sleep, measure);
    } finally {
        if (!removeUpload(file, request)) failure = failure || 'remove';
    }
    return failure;
}
