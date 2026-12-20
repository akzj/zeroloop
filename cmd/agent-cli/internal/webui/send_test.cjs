// Run with: node --test cmd/agent-cli/internal/webui/send_test.cjs
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { test } = require('node:test');
const vm = require('node:vm');

const html = readFileSync(`${__dirname}/index.html`, 'utf8');
function app(globals = {}) {
  let factory;
  vm.runInNewContext(html.match(/<script>([\s\S]*?)<\/script>/)[1], {
    document: { addEventListener: (_, register) => register() },
    Alpine: { data: (_, create) => { factory = create; } },
    ...globals,
  });
  return Object.assign(factory(), { agent: 'a', conn: 'connected', scrollBottom() {}, toast() {} });
}

test('send unlocks on acknowledgement without a run.done notification', async () => {
  const ui = app();
  let ack;
  let calls = 0;
  ui.request = (action, payload) => {
    assert.equal(action, 'send');
    assert.equal(payload.agent_id, 'a');
    calls++;
    return new Promise((resolve) => { ack = resolve; });
  };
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
  ui.onNotify({ event: 'recv_from', payload: { agent: 'a', from: 'user', text: 'question' } });
  ui.onNotify({ event: 'tool', payload: { agent: 'a', type: 'bash', id: 'job_1' } });
  ui.onNotify({ event: 'send_to', payload: { from: 'a', to: 'user', text: 'answer' } });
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

  ui.applySnapshot({ session: { active_agent: 'b' }, history: [] });
  assert.equal(ui.activities.length, 0);
  assert.equal(ui.msgs.length, 0);
});

test('background agent messages and tools never enter the current chat or activity', async () => {
  const ui = app();
  ui.request = () => assert.fail('another agent should not reload anything');
  for (const payload of [
    { from: 'b', to: 'user', text: 'B answered' },
    { to: 'user', text: 'unknown sender' },
    { from: 'b', to: 'c', text: 'unrelated peer' },
    { from: 'b', to: 'a', text: 'incoming peer' },
    { from: 'a', to: 'user', text: 'A answered' },
  ]) ui.onNotify({ event: 'send_to', payload });
  ui.onNotify({ event: 'recv_from', payload: { agent: 'b', from: 'user', text: 'asked B' } });
  ui.onNotify({ event: 'tool', payload: { agent: 'b', type: 'bash', id: 'job_b' } });
  await ui.onNotify({ event: 'run.done', payload: { agent: 'b' } });
  assert.deepEqual(Array.from(ui.msgs, m => m.text), ['A answered']);
  assert.deepEqual(Array.from(ui.activities, a => a.text), ['send_to b → a: incoming peer']);
});

test('switching clears the old view immediately and rejects a late history or initial snapshot', async () => {
  const ui = app();
  ui.applySnapshot({ session: { active_agent: 'a' }, history: [{ seq: 9, role: 'agent', text: 'A history' }] });
  const requests = [];
  ui.request = (action, { agent_id }) => {
    assert.equal(action, 'history');
    return new Promise(resolve => requests.push({ agent_id, resolve }));
  };
  const historyA = ui.runCommand('/history');
  const historyB = ui.onNotify({ event: 'session', payload: { active_agent: 'b' } });
  assert.equal(ui.agent, 'b');
  assert.equal(ui.msgs.length, 0);
  assert.equal(ui.maxSeq, 0);
  ui.onNotify({ event: 'snapshot', payload: { session: { active_agent: 'a' }, history: [{ seq: 1, role: 'agent', text: 'stale snapshot' }] } });
  assert.equal(ui.agent, 'b');
  assert.deepEqual(requests.map(r => r.agent_id), ['a', 'b']);
  requests[1].resolve({ agent_id: 'b', history: [{ seq: 1, role: 'agent', text: 'B history' }] });
  await historyB;
  requests[0].resolve({ agent_id: 'a', history: [{ seq: 10, role: 'agent', text: 'late A history' }] });
  await historyA;
  assert.deepEqual(Array.from(ui.msgs, m => m.text), ['B history']);
});

test('history rejects a wrong owner and an older visit to the same agent', async () => {
  const ui = app();
  const wrongHistory = [{ seq: 99, role: 'agent', text: 'wrong history' }];
  ui.request = async () => ({ agent_id: 'b', history: wrongHistory });
  await ui.loadHistory();
  assert.equal(ui.maxSeq, 0);
  let resolve;
  ui.request = () => new Promise(r => { resolve = r; });
  const oldVisit = ui.loadHistory(true);
  ui.applySession({ active_agent: 'b' });
  ui.applySnapshot({ session: { active_agent: 'a' }, history: [{ seq: 1, role: 'agent', text: 'new visit' }] });
  resolve({ agent_id: 'a', history: wrongHistory });
  await oldVisit;
  assert.deepEqual(Array.from(ui.msgs, m => m.text), ['new visit']);
});

test('hot-reloaded frontend does not render unowned history from an older server', async () => {
  const ui = app();
  let snapshotAgent = 'b';
  ui.request = async (action) => action === 'history'
    ? [{ seq: 99, role: 'agent', text: 'unowned array' }]
    : { session: { active_agent: snapshotAgent }, history: [{ seq: 1, role: 'agent', text: snapshotAgent + ' snapshot' }] };
  await ui.loadHistory();
  assert.equal(ui.msgs.length, 0);
  assert.equal(ui.agent, 'a');
  snapshotAgent = 'a';
  await ui.loadHistory();
  assert.deepEqual(Array.from(ui.msgs, m => m.text), ['a snapshot']);
});

test('late explicit snapshot cannot revert a newer agent selection', async () => {
  const ui = app();
  let resolve;
  ui.request = () => new Promise(r => { resolve = r; });
  const old = ui.reload();
  ui.applySnapshot({ session: { active_agent: 'b' }, history: [{ seq: 1, role: 'agent', text: 'B history' }] });
  resolve({ session: { active_agent: 'a' }, history: [{ seq: 1, role: 'agent', text: 'old A' }] });
  await old;
  assert.equal(ui.agent, 'b');
  assert.deepEqual(Array.from(ui.msgs, m => m.text), ['B history']);
});

test('a synchronous Bash result replaces its call row, but async steps stay separate', () => {
  const ui = app();
  ui.renderHistory([
    { seq: 1, role: 'tool', kind: 'tool_call', tool: 'run_bash', call_id: 'sync', text: 'call sync' },
    { seq: 2, role: 'tool', kind: 'tool_call', tool: 'run_bash', call_id: 'async', text: 'call async' },
  ], true);
  ui.renderHistory([
    { seq: 3, role: 'tool', kind: 'tool_result', tool: 'run_bash', call_id: 'sync', sync: true,
      text: 'quick', status: '同步完成', job_id: 'job1', exit_code: 0 },
    { seq: 4, role: 'tool', kind: 'tool_result', call_id: 'async', text: 'result async' },
    { seq: 5, role: 'system', kind: 'external', text: 'event type=job_finished' },
  ], false);
  assert.deepEqual(Array.from(ui.activities, (a) => ({
    text: a.text, tool: a.tool, status: a.status, jobId: a.jobId, exitCode: a.exitCode,
  })), [
    { text: 'call async', tool: 'run_bash', status: '', jobId: '', exitCode: undefined },
    { text: 'quick', tool: 'run_bash', status: '同步完成', jobId: 'job1', exitCode: 0 },
    { text: 'result async', tool: undefined, status: '', jobId: '', exitCode: undefined },
    { text: 'event type=job_finished', tool: undefined, status: '', jobId: '', exitCode: undefined },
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

test('tool popup stays open when the pointer moves from the row to the panel', async () => {
  let scheduled;
  const ui = app({
    window: { innerWidth: 1280, innerHeight: 800 },
    setTimeout(fn) { scheduled = fn; return 1; },
    clearTimeout() { scheduled = undefined; },
  });
  ui.request = async (action, params) => {
    assert.equal(action, 'tool_detail');
    assert.equal(params.seq, 3);
    return { tool: 'run_bash', input: { command: 'pwd' }, result: { exit_code: 0, stdout: '/tmp\n' } };
  };
  ui.openToolDetail({ key: 'h3', kind: 'tool_result', seq: 3 }, { getBoundingClientRect: () => ({ left: 960, top: 140 }) });
  await new Promise(setImmediate);
  assert.equal(ui.toolParts(ui.toolPopup.detail).find((part) => part.label === 'stdout').text, '/tmp\n');
  ui.scheduleToolClose();
  assert.equal(typeof scheduled, 'function');
  ui.keepToolOpen();
  assert.equal(scheduled, undefined);
  assert.equal(ui.toolPopup.key, 'h3');
  ui.scheduleToolClose();
  scheduled();
  assert.equal(ui.toolPopup, null);
});

test('tool details format fields and preserve exact multiline command and output', () => {
  const ui = app();
  const command = "printf 'hello\\n'\npwd";
  const detail = {
    input: { command, name: 'check' },
    result: { duration_ms: 1766, exit_code: 0, sync: true, status: 'stopped', stdout: 'hello\n' },
  };
  const parts = ui.toolParts(detail);
  assert.equal(ui.toolDetailTitle(detail), 'check');
  assert.deepEqual(Array.from(parts, (part) => part.label), ['命令', 'stdout']);
  assert.equal(parts.find((part) => part.label === '命令').text, command);
  assert.equal(parts.find((part) => part.label === 'stdout').text, 'hello\n');
  const fields = Object.fromEntries(ui.toolSummary(detail).map((field) => [field.key, field.value]));
  assert.equal(fields.duration_ms, '1.77 s');
  assert.equal(fields.exit_code, '0');
  assert.equal(fields.mode, '同步');
  assert.equal(fields.status, '已结束');
  assert.equal(detail.input.command, command);
  assert.equal(detail.result.duration_ms, 1766);
});

test('async tool details merge completion into one summary and prefer job output', () => {
  const ui = app();
  const detail = {
    tool: 'run_bash',
    input: { name: 'build', command: 'make' },
    result: { job_id: 'job_1', name: 'build', status: 'running', async: true, command: 'make' },
    completion: { type: 'job_finished', job_id: 'job_1', name: 'build', status: 'stopped', exit_code: 0, duration_ms: 4430, stdout_total: 12, stderr_total: 0 },
    job: { job_id: 'job_1', stdout: 'ok\n', stderr: '' },
  };
  const parts = ui.toolParts(detail);
  assert.deepEqual(Array.from(parts, (part) => part.label), ['命令', 'stdout']);
  const fields = Object.fromEntries(ui.toolSummary(detail).map((field) => [field.key, field.value]));
  assert.equal(fields.status, '已结束');
  assert.equal(fields.mode, '后台');
  assert.equal(fields.exit_code, '0');
  assert.equal(fields.duration_ms, '4.43 s');
  assert.equal(parts.find((part) => part.label === 'stdout').text, 'ok\n');
});

test('agent cards display independent context and status', () => {
  const ui = app({ window: { innerWidth: 1280, innerHeight: 800 } });
  const a = { id: 'a', context_window_tokens: 10000, status: { State: 'running', context_usage: { total_tokens: 1234 } } };
  const b = { id: 'b', status: { State: 'waiting', Failure: 'failed', context_usage: { total_tokens: 7 } } };
  ui.onNotify({ event: 'agents', payload: [a, b] });
  assert.equal(ui.contextLabel(a), '12.3%');
  assert.equal(ui.contextLabel(b), '7');
  assert.equal(ui.agentState(a), 'running');
  assert.equal(ui.agentState(b), 'failed');
  assert.notEqual(ui.agentStateColor(a), ui.agentStateColor(b));
  ui.applySession({ active_agent: 'a' });
  ui.$nextTick = (render) => render?.();
  ui.$refs = { contextDetails: { getBoundingClientRect: () => ({ width: 312, height: 290 }) } };
  ui.showAgentContext(b, { getBoundingClientRect: () => ({ right: 200, left: 160, top: 100, bottom: 128 }) });
  assert.equal(ui.contextPopup.style.left, '208px');
  assert.equal(ui.contextPopup.style.top, '100px');
  assert.equal(ui.contextCard.id, 'b');
  assert.equal(ui.agent, 'a');
});

test('waiting with an accepted message displays queued until the run starts', () => {
  const ui = app();
  ui.applySession({ active_agent: 'b' });
  const waiting = { State: 'waiting', Pending: 1 };
  ui.applyStatus({ agent: 'b', status: waiting });
  assert.equal(ui.displayState, 'queued');
  assert.equal(ui.agentState({ id: 'b', status: waiting }), 'queued');
  assert.equal(ui.composerLocked, false);
  ui.applyStatus({ agent: 'b', status: { State: 'running', Pending: 0 } });
  assert.equal(ui.displayState, 'running');
});

test('context details fit a narrow viewport and restore keyboard focus after closing', async () => {
  const panel = { getBoundingClientRect: () => ({ width: 304, height: 310 }), contains: (el) => el === panel };
  const document = { activeElement: null, addEventListener: (_, register) => register() };
  panel.focus = () => { document.activeElement = panel; };
  const ui = app({ window: { innerWidth: 320, innerHeight: 520 }, document });
  const card = { id: 'a' };
  const anchor = {
    isConnected: true,
    getBoundingClientRect: () => ({ left: 200, right: 250, top: 403, bottom: 435 }),
    focus() {
      document.activeElement = anchor;
      if (!ui.restoringContextFocus) ui.showAgentContext(card, anchor);
    },
  };
  ui.agents = [card];
  ui.$refs = { contextDetails: panel };
  ui.$nextTick = (render) => render?.();
  ui.showAgentContext(card, anchor, true);
  await Promise.resolve();
  assert.equal(ui.contextPopup.style.left, '8px');
  assert.equal(ui.contextPopup.style.top, '85px');
  assert.equal(document.activeElement, panel);
  ui.closeAgentContext(true);
  assert.equal(ui.contextPopup, null);
  assert.equal(document.activeElement, anchor);
});

test('Context uses the selected automatic compaction limit instead of the model window', () => {
  const ui = app();
  const card = {
    context_window_tokens: 1000000,
    compact_window_tokens: 200000,
    status: { context_usage: { total_tokens: 100000 } },
  };
  assert.equal(ui.contextLimit(card), 200000);
  assert.equal(ui.contextLabel(card), '50%');
  card.status.context_usage = { total_tokens: 0, input_tokens: 175000, output_tokens: 25000 };
  assert.equal(ui.contextLabel(card), '100%');
  card.status.context_usage = { total_tokens: 220000 };
  assert.equal(ui.contextLabel(card), '110%');
  card.compact_window_tokens = 0;
  assert.equal(ui.contextLimit(card), 1000000);
  assert.equal(ui.contextLabel(card), '22%');
  delete card.context_window_tokens;
  assert.equal(ui.contextLabel(card), ui.formatTokens(220000));
});

test('Context shows compression before remeasurement and then returns to measured usage', async () => {
  const ui = app();
  const card = { id: 'a', context_window_tokens: 1000 };
  const snapshot = (status) => ({ session: { active_agent: 'a' }, agents: [{ ...card, status }] });
  ui.applySnapshot(snapshot({ context_usage: { total_tokens: 800 } }));
  ui.contextPopup = { id: 'a' };
  assert.equal(ui.contextLabel(ui.contextCard), '80%');
  assert.equal(ui.contextCompaction(ui.contextCard), '');
  ui.request = async (action) => {
    if (action === 'compact') return { context_from: 12, details: { dropped_count: 3 } };
    assert.equal(action, 'snapshot');
    return snapshot({ context_from: 12 });
  };
  await ui.runCommand('/compact');
  assert.equal(ui.contextLabel(ui.contextCard), '已压缩');
  assert.match(ui.contextCompaction(ui.contextCard), /#12/);
  assert.match(ui.contextUsageNote(ui.contextCard), /下一次模型调用/);
  assert.equal(ui.contextPercent(ui.contextCard), null);
  assert.equal(ui.contextUsed(ui.contextCard), null);
  assert.equal(ui.contextSlices(ui.contextCard).length, 0);
  assert.equal(ui.contextCacheHitRate(ui.contextCard), '—');

  const reconnected = app();
  reconnected.onNotify({ event: 'snapshot', payload: snapshot({ context_from: 12 }) });
  assert.equal(reconnected.contextLabel(reconnected.agents[0]), '已压缩');
  ui.onNotify({ event: 'agents', payload: [{ ...card, status: { context_from: 12, context_usage: { total_tokens: 240 } } }] });
  assert.equal(ui.contextLabel(ui.contextCard), '24%');
  assert.match(ui.contextCompaction(ui.contextCard), /#12/);
  assert.match(ui.contextUsageNote(ui.contextCard), /最近一次成功调用/);
});

test('context cache hit rate uses input tokens and distinguishes zero from missing', () => {
  const ui = app();
  const percent = (value) => new Intl.NumberFormat(undefined, { style: 'percent', maximumFractionDigits: 1 }).format(value);
  const rate = (usage) => ui.contextCacheHitRate({ status: { context_usage: usage } });
  assert.equal(rate({ input_tokens: 1200, cached_tokens: 512, total_tokens: 1800 }), percent(512 / 1200));
  assert.equal(rate({ input_tokens: 1200, cached_tokens: 0 }), percent(0));
  assert.equal(rate({ input_tokens: 1200 }), '—');
  assert.equal(rate({ input_tokens: 0, cached_tokens: 0 }), '—');
  assert.equal(rate({ input_tokens: 100, cached_tokens: 101 }), '—');
});

test('context report segments account for each token once and use the effective limit', () => {
  const ui = app();
  const card = {
    context_window_tokens: 10000, compact_window_tokens: 1000,
    status: { context_usage: { input_tokens: 600, cached_tokens: 200, output_tokens: 200, reasoning_tokens: 40, total_tokens: 800 } },
  };
  const rows = ui.contextRows(card);
  assert.deepEqual(Object.fromEntries(rows.map(r => [r.kind, r.tokens])), { cached: 200, input: 400, output: 200 });
  assert.equal(rows[0].detail, '缓存命中率 ' + ui.contextCacheHitRate(card));
  assert.equal(rows[2].detail, '其中推理 ' + ui.formatTokens(40));
  const widths = () => Object.fromEntries(ui.contextSlices(card).map(s => [s.kind, s.width]));
  assert.deepEqual(widths(), { cached: 20, input: 40, output: 20 });
  card.compact_window_tokens = 400;
  assert.equal(ui.contextLabel(card), '200%');
  assert.deepEqual(widths(), { cached: 25, input: 50, output: 25 });
});

test('context report does not invent a split for missing or inconsistent provider usage', () => {
  const ui = app();
  const card = { context_window_tokens: 1000, status: {} };
  const widths = () => Object.fromEntries(ui.contextSlices(card).map(s => [s.kind, s.width]));
  assert.equal(ui.contextRows(card).length, 0);
  assert.deepEqual(widths(), {});
  card.status.context_usage = { input_tokens: 200, cached_tokens: 0, output_tokens: 100, total_tokens: 400 };
  assert.equal(ui.contextRows(card).find(r => r.kind === 'cached').tokens, 0);
  assert.deepEqual(widths(), { input: 20, output: 10, other: 10 });
  card.status.context_usage.cached_tokens = 201;
  assert.equal(ui.contextRows(card).some(r => r.kind === 'cached'), false);
  card.status.context_usage.total_tokens = 100;
  assert.deepEqual(widths(), { other: 10 });
  delete card.context_window_tokens;
  assert.deepEqual(widths(), {});
});

test('image-only messages require a vision agent and preserve the target', async () => {
  const ui = app();
  ui.agents = [{ id: 'vision', supports_images: true }, { id: 'text' }];
  ui.applySession({ active_agent: 'vision' });
  const data = 'data:image/png;base64,example';
  ui.imageDraft = { data, name: 'sample.png' };
  let sent;
  ui.request = async (action, params) => { sent = { action, ...params }; };
  await ui.send();
  assert.deepEqual(sent, { action: 'send', text: '', image: data, workspace_id: 'local', agent_id: 'vision' });
  assert.equal(ui.imageDraft, null);
  assert.equal(ui.msgs[0].hasImage, true);
  ui.applySession({ active_agent: 'text' });
  ui.imageDraft = { data, name: 'sample.png' };
  ui.request = () => assert.fail('text-only agent must not receive images');
  await ui.send();
});

test('compacting locks the composer and blocks send until finished', async () => {
  const ui = app();
  let resolveCompact;
  let compactCalls = 0;
  ui.request = (action) => {
    if (action === 'compact') {
      compactCalls++;
      return new Promise((resolve) => { resolveCompact = resolve; });
    }
    if (action === 'send') assert.fail('must not send while compacting');
    return Promise.resolve({});
  };
  ui.reload = async () => {};
  const pending = ui.runCommand('/compact');
  assert.equal(ui.compacting, true);
  assert.equal(ui.displayState, 'compacting');
  assert.equal(ui.composerLocked, true);
  ui.input = 'hello';
  await ui.send();
  assert.equal(compactCalls, 1);
  let prevented = 0;
  ui.onKeydown({ key: 'Enter', preventDefault() { prevented++; } });
  assert.equal(prevented, 1);
  resolveCompact({ context_from: 12, details: { dropped_count: 3 } });
  await pending;
  assert.equal(ui.compacting, false);
  assert.equal(ui.composerLocked, false);
});

test('automatic compaction locks only the affected agent and recovers from snapshots', async () => {
  const ui = app();
  ui.applySession({ active_agent: 'a' });
  ui.onNotify({ event: 'compact.start', payload: { agent: 'b', automatic: true } });
  assert.equal(ui.composerLocked, false);
  assert.equal(ui.agentState({ id: 'b' }), 'compacting');
  ui.applySession({ active_agent: 'b' });
  assert.equal(ui.displayState, 'compacting');
  ui.input = 'preserve this draft';
  ui.request = () => assert.fail('must not send from a compacting agent');
  await ui.send();
  assert.equal(ui.input, 'preserve this draft');
  ui.onNotify({ event: 'compact.failed', payload: { agent: 'b', automatic: true, error: 'model unavailable' } });
  assert.equal(ui.composerLocked, false);
  ui.applySnapshot({ session: { active_agent: 'b' }, status: { agent: 'b', compacting: true } });
  assert.equal(ui.composerLocked, true);
  ui.onNotify({ event: 'compact.done', payload: { agent: 'b', automatic: true } });
  assert.equal(ui.composerLocked, false);
});

test('pasting a screenshot attaches a draft without sending it', async () => {
  const ui = app({ FileReader: class {
    readAsDataURL(file) { this.result = file.data; this.onload(); }
  } });
  ui.agents = [{ id: 'vision', supports_images: true }, { id: 'text' }];
  ui.applySession({ active_agent: 'vision' });
  ui.request = () => assert.fail('pasting must not send');
  const file = { type: 'image/png', size: 20, data: 'data:image/png;base64,test' };
  let prevented = 0;
  const event = (items, text = '', files = []) => ({
    clipboardData: { items, files, getData: () => text },
    preventDefault: () => { prevented++; },
  });
  const item = { kind: 'file', type: 'image/png', getAsFile: () => file };
  await ui.pasteImage(event([item]));
  assert.equal(ui.imageDraft.data, file.data);
  assert.equal(ui.imageDraft.name, 'clipboard.png');
  assert.equal(prevented, 1);
  await ui.pasteImage(event([], 'caption', [file]));
  await ui.pasteImage(event([], 'plain text'));
  assert.equal(prevented, 1);
  ui.applySession({ active_agent: 'text' });
  await ui.pasteImage(event([item]));
  assert.equal(ui.imageDraft, null);
  assert.equal(prevented, 1);
});

test('left dock opens by click or temporarily by mouse at the edge', () => {
  let close;
  const ui = app({
    setTimeout: callback => { close = callback; return 1; }, clearTimeout() { close = undefined; },
  });
  ui.$refs = {};
  assert.equal(ui.leftDockOpen, false);
  ui.toggleLeftDock();
  assert.equal(ui.leftDockPinned, true);
  assert.equal(ui.leftDockOpen, true);
  ui.toggleLeftDock();
  assert.equal(ui.leftDockOpen, false);
  ui.peekLeftDock({ pointerType: 'touch' });
  assert.equal(ui.leftDockOpen, false);
  ui.peekLeftDock({ pointerType: 'mouse' });
  assert.equal(ui.leftDockOpen, true);
  assert.equal(ui.leftDockPinned, false);
  ui.scheduleLeftDockClose();
  ui.keepLeftDockOpen();
  assert.equal(close, undefined);
  assert.equal(ui.leftDockOpen, true);
  ui.scheduleLeftDockClose();
  close();
  assert.equal(ui.leftDockOpen, false);
});


test('collapsing Workspace leaves the active group, Agents and chat untouched', () => {
  const ui = app();
  const agents = [{ id: 'a', workspace_id: 'team' }];
  ui.applySnapshot({ session: { workspace_id: 'team', active_agent: 'a' }, agents,
    history: [{ seq: 1, role: 'agent', text: 'current conversation' }] });
  ui.leftDockPinned = true;
  ui.request = () => assert.fail('collapsing the list must not make a server request');
  assert.equal(ui.workspaceExpanded, true);
  ui.toggleWorkspaceList();
  assert.equal(ui.workspaceExpanded, false);
  assert.equal(ui.leftDockOpen, true);
  assert.equal(ui.workspace, 'team');
  assert.equal(ui.agent, 'a');
  assert.equal(ui.agents, agents);
  assert.equal(ui.msgs[0].text, 'current conversation');
  ui.toggleWorkspaceList();
  assert.equal(ui.workspaceExpanded, true);
});

test('new Workspace expands a collapsed list and focuses the creation field', () => {
  const ui = app();
  let focused = false;
  ui.$refs = { workspaceInput: { focus() { focused = true; } } };
  ui.$nextTick = (fn) => fn();
  ui.toggleWorkspaceList();
  ui.toggleWorkspaceCreate();
  assert.equal(ui.workspaceExpanded, true);
  assert.equal(ui.workspaceCreating, true);
  assert.equal(focused, true);
  ui.toggleWorkspaceCreate();
  assert.equal(ui.workspaceCreating, false);
});

test('same-named Agents in two Workspaces do not share live replies, jobs, or history', async () => {
  const ui = app();
  const row = (text) => [{ seq: 1, role: 'agent', text }];
  ui.applySnapshot({ session: { workspace_id: 'local', active_agent: 'bash' }, history: row('local only'),
    jobs: [{ job_id: 'local-job', workspace_id: 'local' }], agents: [{ id: 'bash', workspace_id: 'local' }] });
  ui.input = 'draft for local';
  let resolve;
  ui.request = (action, target) => {
    assert.equal(action, 'history');
    assert.equal(target.workspace_id, 'team');
    assert.equal(target.agent_id, 'bash');
    return new Promise(r => { resolve = r; });
  };
  const switching = ui.onNotify({ event: 'session', payload: { workspace_id: 'team', active_agent: 'bash' } });
  assert.equal(ui.workspace, 'team');
  assert.equal(ui.input, '');
  for (const list of [ui.msgs, ui.jobs, ui.agents]) assert.equal(list.length, 0);
  ui.onNotify({ event: 'send_to', payload: { workspace_id: 'local', from: 'bash', to: 'user', text: 'late local reply' } });
  ui.onNotify({ event: 'jobs', payload: [{ job_id: 'local-job', workspace_id: 'local' }] });
  ui.onNotify({ event: 'agents', payload: [{ id: 'bash', workspace_id: 'local' }] });
  ui.onNotify({ event: 'compact.start', payload: { workspace_id: 'local', agent: 'bash' } });
  assert.equal(ui.compacting, false);
  for (const list of [ui.msgs, ui.jobs, ui.agents]) assert.equal(list.length, 0);
  resolve({ workspace_id: 'team', agent_id: 'bash', history: row('team only') });
  await switching;
  ui.onNotify({ event: 'send_to', payload: { workspace_id: 'team', from: 'bash', to: 'user', text: 'team live reply' } });
  assert.deepEqual(Array.from(ui.msgs, m => m.text), ['team only', 'team live reply']);
});


test('empty Workspace disables sending and drops history from the previous selection', async () => {
  const ui = app();
  ui.applySnapshot({ session: { workspace_id: 'local', active_agent: 'a', llm_id: 'old-model' },
    agents: [{ id: 'a', workspace_id: 'local' }], history: [{ seq: 1, role: 'agent', text: 'old chat' }] });
  let resolve;
  ui.request = (action) => {
    assert.equal(action, 'history');
    assert.equal(ui.workspace, 'local');
    return new Promise(r => { resolve = r; });
  };
  const stale = ui.loadHistory();
  ui.input = 'old draft';
  ui.imageDraft = { data: 'old-image' };
  ui.onNotify({ event: 'session', payload: { workspace_id: 'empty', active_agent: '' } });
  assert.equal(ui.workspace, 'empty');
  assert.equal(ui.agent, '');
  assert.equal(ui.llm, '—');
  assert.equal(ui.input, '');
  assert.equal(ui.imageDraft, null);
  assert.equal(ui.composerLocked, true);
  resolve({ workspace_id: 'local', agent_id: 'a', history: [{ seq: 2, role: 'agent', text: 'late chat' }] });
  await stale;
  ui.onNotify({ event: 'snapshot', payload: { session: { workspace_id: 'local', active_agent: 'a' } } });
  assert.equal(ui.workspace, 'empty');
  assert.equal(ui.msgs.length, 0);
  assert.equal(ui.agents.length, 0);
  ui.request = () => assert.fail('sending from an empty Workspace must not call the server');
  ui.input = 'do not send';
  await ui.send();
});

test('an empty initial snapshot still loads models and allows creating the first Agent', async () => {
  const ui = app();
  const snapshot = (agent) => ({ session: { workspace_id: 'empty', active_agent: agent },
    agents: agent ? [{ workspace_id: 'empty', id: agent }] : [],
    history: [], status: null, jobs: [], llms: [{ id: 'default', default: true }] });
  ui.onNotify({ event: 'snapshot', payload: snapshot('') });
  assert.equal(ui.workspace, 'empty');
  assert.equal(ui.composerLocked, true);
  ui.openNewAgent();
  assert.equal(ui.newAgentLLM, 'default');
  ui.newAgentId = 'explorer';
  ui.request = async (action, target) => {
    if (action === 'new_agent') {
      assert.equal(target.workspace_id, 'empty');
      assert.equal(target.agent_id, 'explorer');
      assert.equal(target.llm_id, 'default');
      return {};
    }
    assert.equal(action, 'snapshot');
    return snapshot('explorer');
  };
  await ui.createAgent();
  assert.equal(ui.agent, 'explorer');
  assert.equal(ui.composerLocked, false);
  ui.onNotify({ event: 'agents', payload: { workspace_id: 'other-empty', items: [] } });
  assert.equal(ui.agents.length, 1);
  ui.onNotify({ event: 'jobs', payload: { workspace_id: 'empty', items: [{ workspace_id: 'empty', job_id: 'own' }] } });
  ui.onNotify({ event: 'jobs', payload: { workspace_id: 'other-empty', items: [] } });
  assert.equal(ui.jobs[0].job_id, 'own');
});

test('hyphenated agent ids are accepted and a stale empty-id error is cleared', async () => {
  const ui = app();
  ui.workspace = 'local';
  ui.llms = [{ id: 'glm', model: 'glm-5.3-flash' }];
  ui.openNewAgent();
  ui.newAgentLLM = 'glm';
  await ui.createAgent();
  assert.equal(ui.modalErr, 'agent id is required');
  assert.equal(ui.isAgentID('glm-dev'), true);
  assert.equal(ui.isAgentID('glm.dev'), false);
  ui.newAgentId = 'glm-dev';
  ui.modalErr = '';
  let created;
  ui.request = async (action, target) => {
    assert.equal(action, 'new_agent');
    created = target;
    return {};
  };
  ui.reload = async () => {};
  await ui.createAgent();
  assert.equal(created.workspace_id, 'local');
  assert.equal(created.agent_id, 'glm-dev');
  assert.equal(created.llm_id, 'glm');
  assert.equal(ui.modal, null);
  assert.equal(ui.modalErr, '');
});
