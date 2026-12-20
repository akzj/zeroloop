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
  assert.deepEqual(sent, { action: 'send', text: '', image: data, agent_id: 'vision' });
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
  ui.applySnapshot({ status: { agent: 'b', compacting: true } });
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
