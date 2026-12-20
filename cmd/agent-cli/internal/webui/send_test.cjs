// Run with: node --test cmd/agent-cli/internal/webui/send_test.cjs
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const vm = require('node:vm');

const html = readFileSync(`${__dirname}/index.html`, 'utf8');
function app() {
  let factory;
  vm.runInNewContext(html.match(/<script>([\s\S]*?)<\/script>/)[1], {
    document: { addEventListener: (_, register) => register() },
    Alpine: { data: (_, create) => { factory = create; } },
  });
  return Object.assign(factory(), { conn: 'connected', scrollBottom() {}, toast() {} });
}

test('send unlocks on acknowledgement without a run.done notification', async () => {
  const ui = app();
  let ack;
  let calls = 0;
  ui.request = () => { calls++; return new Promise((resolve) => { ack = resolve; }); };
  ui.input = 'first';
  const first = ui.send();
  assert.equal(ui.sending, true);
  ui.input = 'second';
  await ui.send();
  assert.equal(calls, 1);
  ack({ accepted: true });
  await first;
  assert.equal(ui.sending, false);
  assert.equal(ui.input, 'second');
  const second = ui.send();
  assert.equal(calls, 2);
  ack({ accepted: true });
  await second;
});

test('disconnect or timeout releases send and preserves the draft', async () => {
  const ui = app();
  ui.request = async () => { throw new Error('ws closed'); };
  ui.input = 'draft';
  await ui.send();
  assert.equal(ui.sending, false);
  assert.equal(ui.input, 'draft');
  assert.equal(ui.msgs.length, 0);
  ui.conn = 'disconnected';
  ui.request = () => assert.fail('must not send while disconnected');
  await ui.send();
  assert.equal(ui.input, 'draft');
});

test('Enter confirms IME composition without sending or cancelling browser input', () => {
  const ui = app();
  let sends = 0;
  let prevented = 0;
  ui.send = () => { sends++; };
  const enter = { key: 'Enter', preventDefault() { prevented++; } };

  ui.composing = true;
  ui.onKeydown(enter);
  ui.composing = false;
  ui.onKeydown({ ...enter, isComposing: true });
  ui.onKeydown({ ...enter, isComposing: false, keyCode: 229 });
  ui.onKeydown({ ...enter, repeat: true });
  ui.onKeydown({ ...enter, shiftKey: true });
  assert.equal(sends, 0);
  assert.equal(prevented, 0);

  ui.onKeydown(enter);
  assert.equal(sends, 1);
  assert.equal(prevented, 1);
});

test('chat and tool activity stay separate for live events and history', () => {
  const ui = app();
  ui.onNotify({ event: 'user', payload: { text: 'question' } });
  ui.onNotify({ event: 'tool', payload: { type: 'bash', id: 'job_1' } });
  ui.onNotify({ event: 'send_to', payload: { to: 'user', text: 'answer' } });
  ui.onNotify({ event: 'send_to', payload: { from: 'a', to: 'b', text: 'peer message' } });
  assert.deepEqual(Array.from(ui.msgs, (m) => m.text), ['question', 'answer']);
  assert.deepEqual(Array.from(ui.activities, (a) => a.text), ['tool bash  job_1', 'send_to a → b: peer message']);

  const history = [
    { seq: 1, role: 'user', text: 'question' },
    { seq: 2, role: 'tool', text: 'call run_bash c1' },
    { seq: 3, role: 'agent', text: 'answer' },
  ];
  ui.renderHistory(history, false);
  ui.renderHistory(history, false);
  assert.deepEqual(Array.from(ui.msgs, (m) => m.text), ['question', 'answer']);
  assert.deepEqual(Array.from(ui.activities, (a) => a.text), ['call run_bash c1']);

  ui.loadedAgent = 'a';
  ui.applySnapshot({ session: { active_agent: 'b' }, history: [] });
  assert.equal(ui.activities.length, 0);
  assert.equal(ui.msgs.length, 0);
});

test('a synchronous Bash result replaces its call row, but async steps stay separate', () => {
  const ui = app();
  ui.renderHistory([
    { seq: 1, role: 'tool', kind: 'tool_call', tool: 'run_bash', call_id: 'sync', text: 'call sync' },
    { seq: 2, role: 'tool', kind: 'tool_call', tool: 'run_bash', call_id: 'async', text: 'call async' },
  ], true);
  ui.renderHistory([
    { seq: 3, role: 'tool', kind: 'tool_result', tool: 'run_bash', call_id: 'sync', sync: true, text: 'quick · job1 · exit=0' },
    { seq: 4, role: 'tool', kind: 'tool_result', call_id: 'async', text: 'result async' },
    { seq: 5, role: 'system', kind: 'external', text: 'event type=job_finished' },
  ], false);
  assert.deepEqual(Array.from(ui.activities, (a) => a.text), [
    'call async', 'run_bash · 同步完成 · quick · job1 · exit=0', 'result async', 'event type=job_finished',
  ]);
  assert.equal(ui.msgs.length, 0);
});

test('chat and tool history keep timestamps and completed job durations', () => {
  const ui = app();
  const at = '2026-12-20T07:20:00Z';
  ui.renderHistory([
    { seq: 1, role: 'user', text: 'legacy' },
    { seq: 2, role: 'agent', text: 'new', at },
    { seq: 3, role: 'tool', text: 'done', at, duration_ms: 0 },
  ], true);
  assert.equal(ui.formatTime(ui.msgs[0].at), '—');
  assert.equal(ui.msgs[1].at, at);
  assert.equal(ui.activities[0].at, at);
  assert.equal(ui.formatDuration(ui.activities[0].durationMS), '0 ms');
  assert.equal(ui.formatDuration(1320), '1.32 s');
  assert.equal(ui.jobDuration({ started_at: at }), null);
  assert.equal(ui.jobDuration({ started_at: at, finished_at: '2026-12-20T07:20:01.320Z' }), 1320);
});
