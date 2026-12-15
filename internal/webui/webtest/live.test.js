/**
 * The shared live-connection layer (issue #176): one stream per run, shared by
 * every view, with an explicit reconnect schedule and a visible status.
 */

import assert from "node:assert/strict";
import test from "node:test";

import { Status, backoffDelay, createLive, createLiveRegistry } from "/assets/core/live.js";

/** A stand-in for EventSource the tests drive by hand. */
class FakeEventSource {
  static opened = [];

  constructor(url) {
    this.url = url;
    this.listeners = new Map();
    this.closed = false;
    FakeEventSource.opened.push(this);
  }

  addEventListener(type, fn) {
    const list = this.listeners.get(type) || [];
    list.push(fn);
    this.listeners.set(type, list);
  }

  close() {
    this.closed = true;
  }

  /** Deliver an event of a type the server sends. */
  emit(type, data) {
    for (const fn of this.listeners.get(type) || []) fn({ type, data, lastEventId: "" });
  }

  open() {
    for (const fn of this.listeners.get("open") || []) fn({});
  }

  fail() {
    for (const fn of this.listeners.get("error") || []) fn({});
  }
}

/** An env with a fake EventSource and a manual clock. */
function fakeEnv() {
  FakeEventSource.opened = [];
  const timers = [];
  return {
    timers,
    env: {
      EventSource: FakeEventSource,
      schedule: (fn, ms) => {
        const timer = { fn, ms, cancelled: false };
        timers.push(timer);
        return timer;
      },
      cancel: (timer) => {
        if (timer) timer.cancelled = true;
      },
      random: () => 0.5,
      online: () => true,
    },
    /** Run the next scheduled reconnect. */
    flush() {
      const pending = timers.filter((t) => !t.cancelled && !t.done);
      for (const timer of pending) {
        timer.done = true;
        timer.fn();
      }
      return pending.length;
    },
  };
}

test("the backoff grows and is capped", () => {
  const options = { base: 500, factor: 2, max: 8000, jitter: 0 };
  assert.equal(backoffDelay(0, options), 500);
  assert.equal(backoffDelay(1, options), 1000);
  assert.equal(backoffDelay(2, options), 2000);
  assert.equal(backoffDelay(10, options), 8000, "the delay is capped");
  assert.equal(backoffDelay(-1, options), 500, "a negative attempt is the first one");
});

test("nothing is opened until a view subscribes", () => {
  const fake = fakeEnv();
  const live = createLive({ url: "/api/v1/runs/run-1/events", env: fake.env });
  assert.equal(live.status(), Status.idle);
  assert.deepEqual(FakeEventSource.opened, []);

  const events = [];
  const unsubscribe = live.subscribe((type, data) => events.push([type, data]));
  assert.equal(live.status(), Status.connecting);
  assert.equal(FakeEventSource.opened.length, 1);
  assert.equal(FakeEventSource.opened[0].url, "/api/v1/runs/run-1/events");

  FakeEventSource.opened[0].open();
  assert.equal(live.status(), Status.live);

  FakeEventSource.opened[0].emit("stage_started", "{}");
  FakeEventSource.opened[0].emit("run", "{}");
  assert.deepEqual(events, [
    ["stage_started", "{}"],
    ["run", "{}"],
  ]);

  unsubscribe();
  assert.equal(FakeEventSource.opened[0].closed, true, "the last subscriber closes the stream");
  assert.equal(live.status(), Status.idle);
});

test("a dropped connection reconnects with backoff and reports the state", () => {
  const fake = fakeEnv();
  const states = [];
  const live = createLive({
    url: "/api/v1/runs/run-1/events",
    env: fake.env,
    onStatus: (status) => states.push(status),
  });
  live.subscribe(() => {});
  FakeEventSource.opened[0].open();
  FakeEventSource.opened[0].fail();

  assert.equal(live.status(), Status.reconnecting);
  assert.equal(fake.timers.length, 1);
  assert.equal(fake.timers[0].ms, 500, "the first retry is the base delay");

  fake.flush();
  assert.equal(FakeEventSource.opened.length, 2, "the stream is reopened");
  FakeEventSource.opened[1].fail();
  assert.equal(fake.timers.at(-1).ms, 1000, "the next retry doubles");
  assert.equal(live.attempts(), 2);

  fake.flush();
  FakeEventSource.opened.at(-1).open();
  assert.equal(live.status(), Status.live);
  assert.equal(live.attempts(), 0, "a successful connection resets the schedule");
  assert.deepEqual(states, [
    Status.connecting,
    Status.live,
    Status.reconnecting,
    Status.live,
  ], "the shell sees connecting, live, reconnecting, live");
});

test("a closed stream is not resurrected by a late subscriber", () => {
  const fake = fakeEnv();
  const live = createLive({ url: "/api/v1/runs/run-1/events", env: fake.env });
  const unsubscribe = live.subscribe(() => {});
  FakeEventSource.opened[0].fail();
  live.close();
  assert.equal(fake.timers[0].cancelled, true, "the pending reconnect is cancelled");
  unsubscribe();
  assert.equal(FakeEventSource.opened.length, 1);
});

test("the registry shares one connection between views and drops it with the last", () => {
  const fake = fakeEnv();
  const registry = createLiveRegistry(fake.env);
  const url = "/api/v1/runs/run-1/events";

  const first = [];
  const second = [];
  const off1 = registry.subscribe(url, { onEvent: (type) => first.push(type) });
  const off2 = registry.subscribe(url, { onEvent: (type) => second.push(type) });
  assert.equal(FakeEventSource.opened.length, 1, "two views, one connection");

  FakeEventSource.opened[0].emit("artifact", "{}");
  assert.deepEqual(first, ["artifact"]);
  assert.deepEqual(second, ["artifact"], "both views see the event");

  off1();
  assert.equal(FakeEventSource.opened[0].closed, false, "the other view is still watching");
  off2();
  assert.equal(FakeEventSource.opened[0].closed, true, "the last view releases the connection");
  assert.equal(registry.get(url), null, "and the pool forgets it");
});

test("an offline browser waits before retrying and shows disconnected", () => {
  const fake = fakeEnv();
  fake.env.online = () => false;
  const states = [];
  const live = createLive({
    url: "/api/v1/runs/run-1/events",
    env: fake.env,
    onStatus: (status) => states.push(status),
  });
  live.subscribe(() => {});
  FakeEventSource.opened[0].fail();
  assert.equal(live.status(), Status.disconnected, "an offline browser is told so");
  assert.ok(fake.timers.length >= 1, "the retry is still scheduled");
  fake.flush();
  assert.equal(FakeEventSource.opened.length, 2, "and it still retries");
  assert.ok(states.includes(Status.disconnected));
});