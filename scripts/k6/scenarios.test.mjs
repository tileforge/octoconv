import { test } from 'node:test';
import assert from 'node:assert/strict';
import { convert, looksValid, resultPath, scenario } from './scenarios.js';

const job = '01234567-1234-1234-1234-0123456789ab';
const origin = 'files.localhost:19100';
const path = '/octoconv/results/' + job + '/accepted/' + job + '/0-file?x=a%2Fb&X-Amz-Signature=' + 'a'.repeat(64);
const url = 'https://' + origin + path;
const created = {status: 202, json: () => job};
const done = {status: 200, json: () => ({job_id: job, status: 'done', download_url: url})};
const limited = {status: 429, headers: {'Retry-After': '12'}};
const file = {status: 200, body: new Uint8Array([80, 75, 3, 4, ...Array(40).fill(0)]).buffer};

function exercise(...responses) {
    const calls = [], pauses = [];
    let accepted = 0;
    const request = (stage, target) => {
        calls.push([stage, target]);
        return responses.shift();
    };
    const error = convert({target: 'zip'}, origin, request, s => pauses.push(s), () => accepted++);
    return {error, calls, pauses, accepted};
}

test('profiles cap concurrent work and return to one user', () => {
    assert.equal(scenario('smoke', 3).iterations, 3);
    assert.equal(scenario('load').vus, 4);
    assert.equal(scenario('load', 3, 1, 2).vus, 2);
    assert.equal(scenario('soak', 3, 5).duration, '5m');
    for (const name of ['stress', 'spike']) {
        const {stages} = scenario(name);
        assert.equal(Math.max(...stages.map(s => s.target)), 8);
        assert.equal(stages.at(-1).target, 1);
    }
});

test('a refused creation never resubmits', () => {
    const r = exercise(limited);
    assert.equal(r.error, 'create');
    assert.deepEqual(r.pauses, [12]);
    assert.equal(r.calls.length, 1);
    assert.equal(r.accepted, 0);
});

test('retry a throttled GET for the same job and preserve the signed query', () => {
    const r = exercise(created, limited, done, file);
    assert.deepEqual(r.pauses, [0.1, 12]);
    assert.deepEqual(r.calls, [['create', '/v1/jobs'], ['poll', '/v1/jobs/' + job],
                               ['poll', '/v1/jobs/' + job], ['download', path]]);
    assert.equal(r.error, null);
    assert.equal(r.accepted, 1);
});

test('reject another storage origin, another job, unsigned links and redirects', () => {
    for (const link of [url.replace(origin, 'other'), url.replace(job, job.toUpperCase()),
                        url.split('?')[0], url.replace('https:', 'http:'), url + '#fragment'])
        assert.equal(resultPath(link, origin, job), null);
    assert.equal(exercise(created, done, {status: 302}).error, 'download');
    assert.equal(exercise(created, {status: 200, json: () => ({job_id: 'other'})}).error, 'mismatch');
});

test('fail on job errors, empty files and wrong signatures', () => {
    assert.equal(exercise(created, {status: 200, json: () => ({job_id: job, status: 'failed'})}).error, 'failed');
    assert.equal(exercise(created, done, {status: 200, body: null}).error, 'artifact');
    for (const target of ['png','pdf','jpg']) assert.equal(looksValid(target, file.body), false);
});
