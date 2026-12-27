// Each VU holds at most one active job. Leave time for in-flight conversions.
export function scenario(profile, count, minutes) {
    const end = { gracefulStop: '3m' };
    if (profile === 'smoke') {
        return { ...end, executor: 'shared-iterations', vus: 1, iterations: count, maxDuration: '8m' };
    }
    if (profile === 'load' || profile === 'soak') {
        return { ...end, executor: 'constant-vus', vus: 4, duration: profile === 'load' ? '60s' : minutes + 'm' };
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

function retryDelay(response) {
    return Math.min(60, Math.max(1, Number(response.headers['Retry-After']) || 60));
}

export function convert(input, endpoint, request, sleep, admitted) {
    const start = Date.now();
    const create = request('create', '/v1/jobs', input);
    if (create.status === 429) sleep(retryDelay(create));
    if (create.status !== 202) return 'create';
    admitted();
    const id = create.json('job_id');
    if (typeof id !== 'string' || !/^[0-9a-f-]{36}$/.test(id)) return 'job_id';
    let delay = 0.1;
    while (Date.now() - start < 120000) {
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
