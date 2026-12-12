import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
const source = await readFile(new URL('../web/static/sdk/yard.js', import.meta.url), 'utf8');
const {yard, YardError} = await import('data:text/javascript;base64,' + Buffer.from(source).toString('base64'));
test('SDK sends token, JSON and encoded path; unwraps values', async () => {
  const calls = [];
  globalThis.fetch = async (url, options) => { calls.push([url,options]); return new Response(JSON.stringify(url.endsWith('csrf-token') ? {csrfToken:'token'} : {key:'a b',value:42}), {status:200,headers:{'Content-Type':'application/json'}}); };
  assert.equal((await yard.kv.set('a b',42)).value, 42);
  assert.equal(calls[1][0], '/_platform/v1/kv/a%20b');
  assert.equal(calls[1][1].headers['X-CSRF-Token'],'token');
  assert.equal(calls[1][1].body,'{"value":42}');
  assert.equal(await yard.kv.get('a b'),42);
});
test('SDK exposes structured errors and encodes list filters', async () => {
  globalThis.fetch = async (url) => { assert.match(url, /filter=/); return new Response(JSON.stringify({error:{code:'invalid_filter',message:'Bad filter'}}),{status:400}); };
  await assert.rejects(yard.db.collection('tasks').get({filter:{done:false}}), e => e instanceof YardError && e.status===400 && e.code==='invalid_filter');
});
test('SDK uses multipart upload and unwraps worker result', async () => {
  const calls=[];
  globalThis.fetch=async (url, options)=>{calls.push([url,options]);return new Response(JSON.stringify(url.endsWith('csrf-token')?{csrfToken:'t'}:url.endsWith('/files')?{id:'f'}:{result:'ok'}));};
  await yard.storage.upload(new File(['hello'],'a.txt'));
  assert.equal(calls[1][1].body.get('file').name,'a.txt');
  assert.equal(calls[1][1].headers['Content-Type'],undefined);
  assert.equal(await yard.workers.call('greet',{name:'A'}),'ok');
});
test('worker call without input sends JSON null', async () => {
  const calls = [];
  globalThis.fetch = async (url, options) => {
    calls.push([url, options]);
    return new Response(JSON.stringify(url.endsWith('csrf-token') ? {csrfToken: 't'} : {result: null}));
  };
  assert.equal(await yard.workers.call('empty'), null);
  assert.equal(calls[1][1].body, 'null');
});
