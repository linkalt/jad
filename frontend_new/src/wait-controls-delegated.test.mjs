// T-014: a profile_message run viewed in the delegated profile's own pane.
//
// The backend decides whether that run may offer wait controls (its
// `can_stop` flag, opt-in through the caller's `wait_controls` setting). The
// frontend has no setting of its own: the pane shows what the payload says and
// posts the release for that pane's own profile. These tests pin that the
// pane's "busy for <caller>" state never hides or reroutes the controls.
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {after, test} from 'node:test';

const originalFetch = globalThis.fetch;
const requests = [];
const responses = [];
globalThis.fetch = async (input, init = {}) => {
  requests.push({url: String(input), method: init.method ?? 'GET', body: init.body});
  const response = responses.shift();
  assert.ok(response, 'unexpected API request');
  return typeof response === 'function' ? response(init) : response;
};

const {attachSessionRun, releaseSessionRunWait, steerSessionRun} = await import('./api.ts');
const {
  applyWaitControlsToBoxState,
  completeWaitReleaseInBoxState,
  findActiveWaitForCall,
  openWaitBoxForCall,
  resolveActiveWaitForBox,
  settleWaitBoxOnRunEnd,
} = await import('./wait-controls.ts');
const {
  profileOfViewKey,
  rowProfileMessageCaller,
  rowRunStatus,
  sessionListRows,
  viewKey,
} = await import('./session-views.ts');

after(() => {
  globalThis.fetch = originalFetch;
});

function sse(event, data) {
  return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
}

function streamResponse(events) {
  const body = events.map(({event, data}) => sse(event, data)).join('');
  return new Response(body, {headers: {'Content-Type': 'text/event-stream'}});
}

function waitEntry(overrides = {}) {
  return {
    wait_id: 'w_exec',
    call_id: 'call_exec',
    effective_wait_ms: 60000,
    started_at: '2026-01-01T00:00:00Z',
    deadline_at: '2026-01-01T00:01:00Z',
    can_stop: true,
    ...overrides,
  };
}

// Executor's run, started by Master through profile_message, as the session list reports it.
const session = {
  run: {status: 'running', turn_id: 'turn-master'},
  runsByProfile: {
    executor: {status: 'running', turn_id: 'turn-exec', source: 'profile_message', caller: 'master'},
  },
};
const executorRow = sessionListRows(
  [{id: 'sess-1', title: 'One'}],
  [{sessionRef: 'sess-1', profile: 'executor'}],
)[1];

test('the Executor pane attaches to its own delegated run, which the busy header only decorates', () => {
  // The attach effect reads the pane's run through rowRunStatus: Executor's, not Master's.
  assert.equal(rowRunStatus(executorRow, session)?.turn_id, 'turn-exec');
  // The header names the caller; that is all the source/caller pair is used for.
  assert.equal(rowProfileMessageCaller(executorRow, session), 'master');
  assert.equal(profileOfViewKey(viewKey('sess-1', 'executor')), 'executor');
});

test('a delegated pane shows controls only for a can_stop entry in the payload', () => {
  const noPayload = undefined;
  assert.equal(findActiveWaitForCall('call_exec', noPayload), undefined);

  const refused = {turn_id: 'turn-exec', seq: 1, active: [waitEntry({can_stop: false})]};
  assert.equal(findActiveWaitForCall('call_exec', refused)?.can_stop, false);
  const box = openWaitBoxForCall(undefined, 'call_exec', refused);
  assert.equal(resolveActiveWaitForBox(box, refused), undefined);
  assert.equal(box.canMessage, false);

  const allowed = {turn_id: 'turn-exec', seq: 2, active: [waitEntry()]};
  assert.equal(findActiveWaitForCall('call_exec', allowed)?.can_stop, true);
  const openBox = openWaitBoxForCall(undefined, 'call_exec', allowed);
  assert.equal(openBox.waitId, 'w_exec');
  assert.equal(resolveActiveWaitForBox(openBox, allowed)?.wait_id, 'w_exec');
  assert.equal(openBox.canMessage, true);
});

test('the pane streams wait_controls from its own profile run and releases with that profile, wait and message', async () => {
  requests.length = 0;
  responses.length = 0;
  const payload = {
    turn_id: 'turn-exec',
    seq: 3,
    active: [waitEntry()],
  };
  responses.push(
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-exec', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
      {event: 'wait_controls', data: payload},
      {event: 'done', data: {}},
    ]),
    new Response(
      JSON.stringify({
        wait_release: {
          wait_id: 'w_exec',
          call_id: 'call_exec',
          request_id: 'req_1',
          status: 'released',
          elapsed_ms: 1000,
          remaining_ms: 59000,
        },
      }),
      {status: 200, headers: {'Content-Type': 'application/json'}},
    ),
    new Response(
      JSON.stringify({steer: {turn_id: 'turn-exec', pending: 1}}),
      {status: 202, headers: {'Content-Type': 'application/json'}},
    ),
  );

  const profile = profileOfViewKey(viewKey('sess-1', 'executor'));
  const seen = [];
  await attachSessionRun('sess-1', {
    profile,
    onWaitControls: (turnId, state) => seen.push({turnId, state}),
  });
  assert.match(requests[0].url, /\/sessions\/sess-1\/run\/stream\?profile=executor$/);
  assert.deepEqual(seen, [{turnId: 'turn-exec', state: payload}]);

  const released = await releaseSessionRunWait(
    'sess-1',
    {wait_id: 'w_exec', request_id: 'req_1', message: 'Use the cache'},
    profile,
  );
  assert.equal(released.status, 'released');
  assert.equal(requests[1].method, 'POST');
  assert.match(requests[1].url, /\/sessions\/sess-1\/run\/wait\/release\?profile=executor$/);
  assert.deepEqual(JSON.parse(requests[1].body), {
    wait_id: 'w_exec',
    request_id: 'req_1',
    message: 'Use the cache',
  });

  // A follow-up message to the same run goes to the same profile too.
  await steerSessionRun('sess-1', 'And then?', profile);
  assert.match(requests[2].url, /\/sessions\/sess-1\/run\/steer\?profile=executor$/);
});

test('a release in flight when the wait or the run ends leaves no live controls behind', () => {
  const live = {turn_id: 'turn-exec', seq: 1, active: [waitEntry()]};
  const submitting = {...openWaitBoxForCall(undefined, 'call_exec', live), draft: 'Use the cache', isSubmitting: true};

  // The wait finished first: the next payload no longer lists it, so the panel
  // stops offering "stop wait" for it and does not borrow another call's wait.
  const waitDone = {turn_id: 'turn-exec', seq: 2, active: []};
  const afterWait = applyWaitControlsToBoxState(submitting, waitDone);
  assert.equal(afterWait.waitId, undefined);
  assert.equal(resolveActiveWaitForBox(afterWait, waitDone), undefined);
  // An entry the backend does not allow stopping is never rebound as a stoppable wait.
  const notStoppable = {turn_id: 'turn-exec', seq: 3, active: [waitEntry({wait_id: 'w_next', can_stop: false})]};
  assert.equal(applyWaitControlsToBoxState(submitting, notStoppable).waitId, undefined);

  // The run finished first: the box is settled, keeps the draft and cannot message.
  const afterRun = settleWaitBoxOnRunEnd(submitting, 'Done.');
  assert.equal(afterRun.waitId, undefined);
  assert.equal(afterRun.isSubmitting, false);
  assert.equal(afterRun.canMessage, false);
  assert.equal(afterRun.draft, 'Use the cache');

  // The release won: the message joins the thread and the entry is gone.
  const released = completeWaitReleaseInBoxState(submitting, 'w_exec', 'req_1', 'Use the cache');
  assert.equal(released.waitId, undefined);
  assert.equal(released.thread.at(-1)?.text, 'Use the cache');
});

test('App and ViewPane do not gate wait controls on the profile_message busy state or the run source', () => {
  const app = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  const pane = readFileSync(new URL('./components/ViewPane.tsx', import.meta.url), 'utf8');
  const between = (text, from, to) => {
    const start = text.indexOf(from);
    assert.ok(start >= 0, `missing ${from}`);
    const end = text.indexOf(to, start + from.length);
    assert.ok(end > start, `missing ${to}`);
    return text.slice(start, end);
  };

  // The pane's transcript controls and message panel never read the busy caller.
  const controls = between(pane, 'const waitControlsValue', 'const activityKey');
  assert.equal(controls.includes('profileMessageCaller'), false);
  const panel = between(pane, "{panel === 'wait' && waitPanel !== undefined && (", '</VStack>');
  assert.equal(panel.includes('profileMessageCaller'), false);
  // Every use of the busy caller is the header's note, tint, mark and spinner label.
  const headerStart = pane.indexOf('{profileMessageCaller === undefined ? null : (');
  const headerEnd = pane.indexOf('{showHeader && (', headerStart);
  assert.ok(headerStart >= 0 && headerEnd > headerStart);
  const uses = [...pane.matchAll(/profileMessageCaller/g)].map(match => match.index);
  const outside = uses.filter(index => index < headerStart && index > pane.indexOf('profileMessageCaller,'));
  assert.deepEqual(outside, []);
  assert.equal(
    /waitControls|waitPanel|WaitMessagesPanel|onOpenWaitBox/.test(
      pane.slice(headerStart, pane.indexOf('{onClose === undefined ? null : (', headerStart)),
    ),
    false,
  );

  // The stored state, its recorder and the panel builder do not look at the source.
  const record = between(app, 'const recordWaitControls = useCallback', 'const clearWaitControlsForView');
  assert.equal(/source|profile_message|profileMessageCaller/.test(record), false);
  const builder = between(app, 'const waitPanelViewFor = ', 'const paneCommandDrawer');
  assert.equal(/source|profile_message|profileMessageCaller/.test(builder), false);
  // The attach effect picks the run of the pane's own row and does not look at the source.
  const attach = between(app, 'const run = rowRunStatus(activeRow, activeSession);', '}, [activeProfile, activeRowSession');
  assert.equal(/source|profile_message|profileMessageCaller/.test(attach), false);
  // The release is posted for the pane's own profile.
  const release = between(app, 'const releaseWaitForView = useCallback', 'const activeSessionIdRef');
  assert.match(release, /const profile = profileOfViewKey\(viewKey\);/);
  assert.match(release, /releaseSessionRunWait\(\s*session\.sessionRef,[\s\S]*?\},\s*profile,/);
});
