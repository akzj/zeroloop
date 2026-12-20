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
