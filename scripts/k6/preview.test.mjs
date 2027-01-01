import { test } from 'node:test';
import assert from 'node:assert/strict';
import { preview, previewPair, syncConvert, upload, validPreview } from './scenarios.js';

const id = '01234567-1234-1234-1234-0123456789ab';
const revision = '4517ea84-4a19-449b-8708-32e81c935f1f';
const location = '/v1/jobs/' + id;
const endpoint = 'files.localhost:19100';
const jpeg = new Uint8Array([255,216,255,...Array(36).fill(12),255,217]).buffer;
const image = {status: 200, body: jpeg, headers: {Location: location, 'Content-Disposition': 'attachment; filename=demo.jpg'}};
const later = {status: 202, headers: {Location: location, 'Retry-After': '2'}, json: () => id};

function sync(wait, ...responses) {
    let accepted = 0;
    const paths = [], pauses = [], modes = [];
    const request = (stage, path) => {paths.push(path); return responses.shift();};
    const error = syncConvert({target:'jpg'}, endpoint, wait, request,
        n => pauses.push(n), () => accepted++, mode => modes.push(mode));
    return {error, paths, pauses, modes, accepted};
}

test('accept a valid direct attachment and reject missing identity, redirects and bogus bytes', () => {
    assert.deepEqual(sync(5, image), {error:null, paths:['/v1/jobs/sync?wait=5'], pauses:[], modes:['direct'], accepted:1});
    assert.equal(sync(0, image).error, 'attachment');
    assert.equal(sync(5, {...image, headers:{Location:location}}).error, 'attachment');
    assert.equal(sync(5, {...image, body: new ArrayBuffer(10)}).error, 'artifact');
    for (const target of ['', location + '?key', location + '/events', 'https://other.invalid' + location]) {
        const run = sync(5, {...image, headers:{Location:target}});
        assert.equal(run.error, 'location');
        assert.equal(run.paths.length, 1);
    }
    for (const status of [302,409,503]) {
        const run = sync(5, {...image, status});
        assert.equal(run.error, 'sync');
        assert.equal(run.paths.length, 1);
    }
});

test('202 honors Retry-After, polls the same job and downloads once without replaying the POST', () => {
    const path = '/octoconv/results/' + id + '/0-input.jpg?X-Amz-Signature=' + 'a'.repeat(64);
    const done = {status:200, json:()=>({job_id:id,status:'done',download_url:'https://' + endpoint + path})};
    assert.deepEqual(sync(0,later,done,image), {error:null, paths:['/v1/jobs/sync?wait=0',location,path],
        pauses:[2], modes:['deferred'], accepted:1});
    assert.equal(sync(1,{...later,json:()=>revision}).error, 'mismatch');
    assert.equal(sync(1,later,{...done,json:()=>({job_id:revision})}).error, 'mismatch');
});

const input = {kind:'cad', target:'webp', body: new ArrayBuffer(147)};
const file = {id, version:revision, kind:input.kind, target:input.target};
const uploaded = {status:201, json:()=>({...file, size_bytes:147})};
const webp = new Uint8Array(64);
webp.set([82,73,70,70,56,0,0,0,87,69,66,80,86,80,56,76,44,0,0,0,47]);
new DataView(webp.buffer).setUint32(21,383 | (383 << 14),true);
const ready = {status:200, headers:{'Content-Type':'image/webp'}, body:webp.buffer};
const removed = {status:204};

test('check lossless WebP and PNG encoding and both dimensions', () => {
    assert.equal(validPreview('webp',384,webp.buffer),true);
    assert.equal(validPreview('webp',512,webp.buffer),false);
    assert.equal(validPreview('webp',384,webp.slice(0,55).buffer),false);
    const png = new Uint8Array(80);
    png.set([137,80,78,71,13,10,26,10,0,0,0,13,73,72,68,82,0,0,1,128,0,0,1,128]);
    png.set([73,69,78,68],72);
    assert.equal(validPreview('png',384,png.buffer),true);
    png[23] = 0;
    assert.equal(validPreview('png',384,png.buffer),false);
    assert.equal(validPreview('webp',384,png.buffer),false);
});

test('cold and repeat access the same variant and delete exactly the uploaded version', () => {
    const calls = [], times = [], pauses = [];
    const responses = [uploaded,later,ready,ready,removed];
    const error = previewPair(input, (stage,path) => {
        calls.push([stage,path]); return responses.shift();
    }, n => pauses.push(n), name => times.push(name));
    const path = '/v1/files/' + id + '/preview?width=384&format=webp&wait=5&mode=technical';
    assert.equal(error,null);
    assert.deepEqual(calls,[['upload','/v1/library/upload'],['cold',path],['cold',path],['repeat',path],
        ['remove','/v1/library/' + id + '?version=' + revision]]);
    assert.deepEqual(times,['cold','repeat']);
    assert.deepEqual(pauses,[2]);
});

test('reject invalid upload receipts, changed pending IDs and invalid preview responses', () => {
    for (const invalid of [{id:'..'}, {version:revision+'#'}, {size_bytes:1}]) {
        assert.equal(upload(input,()=>({status:201,json:()=>({...uploaded.json(),...invalid})})),null);
    }
    const responses = [later,{...later,headers:{Location:'/v1/jobs/'+revision},json:()=>revision}];
    assert.equal(preview(file,'cold',()=>responses.shift(),()=>{},()=>{}),'mismatch');
    for (const bad of [{status:404}, {...ready,body:null}, {...ready,headers:{'Content-Type':'text/html'}}]) {
        const stages = [], replies = [uploaded,bad,removed];
        assert.ok(previewPair(input,stage=>{stages.push(stage);return replies.shift();},()=>{},()=>{}));
        assert.deepEqual(stages,['upload','cold','remove']);
    }
    const replies = [uploaded,ready,ready,{status:409}];
    assert.equal(previewPair(input,()=>replies.shift(),()=>{},()=>{}),'remove');
});

test('preview retries follow server hints with the gallery fallback and retry budget', () => {
    const busy = {status:429,headers:{}}, waits = [];
    const retries = [busy,{status:429,headers:{'Retry-After':'3'}},ready];
    assert.equal(preview(file,'warm',()=>retries.shift(),n=>waits.push(n),()=>{}),null);
    assert.deepEqual(waits,[1,3]);
    let calls=0;
    assert.equal(preview(file,'cold',()=>{calls++;return busy;},()=>{},()=>{}),'cold');
    assert.equal(calls,3);
    assert.equal(preview(file,'cold',()=>({status:429,headers:{'Retry-After':'120'}}),
        ()=>assert.fail('long waits should stop the iteration'),()=>{}),'timeout');
});
