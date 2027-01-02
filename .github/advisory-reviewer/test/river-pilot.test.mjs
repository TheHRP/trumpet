import { describe, test } from "node:test";
import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { changedPaths, openRiverPilot, RIVER_PILOT_MODEL, RIVER_PILOT_SECOND_MODEL, snapshot } from "../river-pilot.mjs";

const localReview = join(dirname(dirname(fileURLToPath(import.meta.url))), "local-review.mjs");
const AWS = /AWS|Bedrock|\bPi\b/;

const REVIEW = [
  "What this change does: Changes one file. Load is one caller.",
  "### Should fix",
  "1. **Finding** (`tracked.txt:L1-L1`)",
  "   - **Problem:** It breaks.",
  "Verdict: fix 1 first.",
].join("\n");

/**
 * A repository with one change, and a fake River Pilot that keeps each thread in
 * a file, t1 for chunk 1 and t1b for its second attempt, and logs its calls. `models` is JavaScript that replaces
 * what the model list does; `start`, `wait`, `list`, `stop` and `move` run first in
 * those thread commands.
 */
function setup({ models, start = "", wait = "", list = "", stop = "", move = "" } = {}) {
  const dir = mkdtempSync(join(tmpdir(), "trumpet-river-test-"));
  const repo = join(dir, "repo");
  const temp = join(dir, "tmp"); // so that a test sees what a run leaves behind
  mkdirSync(repo);
  mkdirSync(temp);
  const git = (...args) => {
    const run = spawnSync("git", args, { cwd: repo, encoding: "utf8" });
    assert.equal(run.status, 0, run.stderr);
  };
  git("init", "-q");
  git("config", "user.name", "Local Review Test");
  git("config", "user.email", "local-review@example.invalid");
  git("config", "commit.gpgsign", "false");
  writeFileSync(join(repo, "tracked.txt"), "one\n");
  git("add", ".");
  git("commit", "-q", "-m", "base");
  writeFileSync(join(repo, "tracked.txt"), "two\n");

  const state = join(dir, "state");
  mkdirSync(state);
  const cli = join(dir, "river-pilot");
  writeFileSync(cli, `#!${process.execPath}
const { appendFileSync, readdirSync, readFileSync, renameSync, writeFileSync } = require("node:fs");
const { join } = require("node:path");
const [, , , ...args] = process.argv;
const repo = ${JSON.stringify(repo)};
const dir = ${JSON.stringify(state)};
const readState = () => Object.fromEntries(readdirSync(dir).filter((name) => /^t\\d+[b-d]?$/.test(name))
  .map((name) => [name, JSON.parse(readFileSync(join(dir, name), "utf8"))]));
const update = (id, change) => {
  const now = { ...readState()[id], ...change };
  writeFileSync(join(dir, "new-" + id), JSON.stringify(now));
  renameSync(join(dir, "new-" + id), join(dir, id));
};
const git = (...args) => require("node:child_process").execFileSync("git", args, { cwd: repo });
const say = (value) => console.log(typeof value === "string" ? value : JSON.stringify(value));
const option = (name) => args[args.indexOf(name) + 1];
const sleep = (ms) => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
appendFileSync(join(dir, "calls"), JSON.stringify(args) + "\\n");
const finish = (code) => process.exit(code);
const command = args.slice(0, 2).join(" ");
if (command === "backend models") {
  ${models ?? `say({ models: [{ id: ${JSON.stringify(RIVER_PILOT_MODEL)} }, { id: ${JSON.stringify(RIVER_PILOT_SECOND_MODEL)} }], errors: [], unavailable: [] });`}
} else if (command === "thread new") {
  const message = readFileSync(0, "utf8");
  const id = "t" + option("--title").match(/chunk (\\d+) of/)[1] + ({ 2: "b", 3: "c", 4: "d" }[option("--title").match(/attempt (\\d)/)?.[1]] ?? "");
  ${start}
  update(id, { title: option("--title"), status: "running", placement: "active", cwd: option("--cwd"), model: option("--model"), message });
  say({ threadId: id, requestId: "r1" });
} else if (command === "thread wait") {
  const id = args[2];
  const { cwd } = readState()[id];
  const settle = (status) => update(id, { status });
  ${wait}
  settle("idle");
  say({ state: "completed", outcome: "replied", reply: ${JSON.stringify(REVIEW)}, threadId: id, requestId: "r1" });
} else if (command === "thread list") {
  ${list}
  say(Object.entries(readState()).filter(([, t]) => t.placement !== "retired").map(([id, t]) => ({ id, title: t.title, status: t.status })));
} else if (command === "thread stop") {
  ${stop}
  update(args[2], { status: "idle", stopped: true });
  say({ done: "Stopped" });
} else if (command === "thread move") {
  ${move}
  update(args[2], { placement: args[3] });
  say({ done: "Moved" });
} else {
  finish(64);
}
`, { mode: 0o755 });

  // A fake Pi that only notes that it was started.
  const pi = join(dir, "pi.mjs");
  writeFileSync(pi, `import { writeFileSync } from "node:fs"; writeFileSync(${JSON.stringify(join(state, "pi"))}, "");`);

  // REVIEW_BACKEND stays unset: River Pilot is the default.
  const env = { ...process.env, RIVER_PILOT_CLI: cli, PI_CLI: pi, PI_CODING_AGENT_DIR: join(dir, "agent"), TMPDIR: temp };
  delete env.REVIEW_BACKEND;
  delete env.RIVER_PILOT_MODEL;
  delete env.KEEP_REVIEW_TEMP;
  return {
    repo, temp, env, git,
    state: () => ({
      calls: existsSync(join(state, "calls"))
        ? readFileSync(join(state, "calls"), "utf8").trim().split("\n").map((line) => JSON.parse(line))
        : [],
      threads: Object.fromEntries(readdirSync(state).filter((name) => /^t\d+[b-d]?$/.test(name))
        .map((name) => [name, JSON.parse(readFileSync(join(state, name), "utf8"))])),
    }),
    piStarted: () => existsSync(join(state, "pi")),
    left: () => spawnSync("ls", ["-A", temp], { encoding: "utf8" }).stdout,
    remove: () => rmSync(dir, { recursive: true, force: true }),
  };
}

/**
 * Run one review to its end without blocking the other tests. Only a run that
 * asks for Pi may start it, whatever fails.
 */
function review(fake, env = {}) {
  return new Promise((resolve) => {
    const child = spawn(process.execPath, [localReview, "--base", "HEAD"], {
      cwd: fake.repo, env: { ...fake.env, ...env }, timeout: 60_000,
    });
    let stdout = "";
    let stderr = "";
    child.stdout.on("data", (data) => { stdout += data; });
    child.stderr.on("data", (data) => { stderr += data; });
    child.on("close", (status) => resolve({ status, stdout, stderr }));
  }).then((run) => {
    assert.equal(fake.piStarted(), env.REVIEW_BACKEND === "pi", "whether Pi was started");
    return run;
  });
}

describe("River Pilot backend", { skip: process.platform === "win32", concurrency: 8 }, () => {
  test("River Pilot reviews a copy and its report names the backend and the model", async () => {
    const fake = setup();
    try {
      const run = await review(fake);
      assert.equal(run.status, 0, run.stderr);
      assert.match(run.stdout, /1\. \*\*Finding\*\*/);
      assert.match(run.stdout, new RegExp(`Reviewer: River Pilot, effort high, model ${RIVER_PILOT_MODEL} \\(chunk 1\\)\\. Cost: not available`));
      assert.doesNotMatch(run.stdout + run.stderr, /\$0/);
      assert.match(run.stderr, /the code goes to River, which may keep it, and this reviewer's tools are not limited/);

      const { calls, threads } = fake.state();
      const { cwd, message, placement, stopped } = threads.t1;
      assert.ok(!cwd.startsWith(fake.repo) && cwd.includes("trumpet-review-"), cwd);
      assert.match(message, /Read and search only/);
      assert.match(message, /Your final answer must use exactly one of these forms/);
      assert.match(message, /Review the local working-tree change/);
      assert.equal(placement, "retired");
      assert.equal(stopped, undefined, "a finished thread needs no stop");
      assert.ok(!calls.some((args) => ["approve", "answer"].includes(args[0])));
      assert.equal(fake.left(), "", "the copy is removed");
    } finally {
      fake.remove();
    }
  });

  // What `thread wait` prints with each exit code, as the app did on 2027-01-01.
  const exits = [
    [1, { outcome: "failed", reply: "The model is over its limit." }, /could not finish the review[\s\S]*over its limit/],
    [2, { approval: { id: "a1", text: "Run rm?" } }, /asked for an answer or an approval/, "idle"],
    [3, { state: "running" }, /timed out after 15 minutes/],
    [64, "", /did not accept the command line/],
    [69, { error: "no River Pilot daemon answers" }, /is not running, or is too old[\s\S]*Open the River Pilot app[\s\S]*Ergo, which is paid: REVIEW_BACKEND=pi/],
    [70, { error: "no such thread" }, /refused the call[\s\S]*no such thread/],
  ];
  for (const [code, output, expected, status = "running"] of exits) {
    test(`River Pilot exit code ${code} is a failed review with a plain message`, async () => {
      const fake = setup({ wait: `settle("${status}"); say(${JSON.stringify(output)}); finish(${code});` });
      try {
        const run = await review(fake);
        assert.equal(run.status, 1);
        assert.equal(run.stdout, "");
        assert.match(run.stderr, expected);
        assert.doesNotMatch(run.stderr, AWS);
        const { calls, threads } = fake.state();
        assert.ok(!calls.some((args) => ["approve", "answer"].includes(args[0])));
        assert.equal(threads.t1.stopped, true, "an unfinished thread is stopped");
        assert.equal(threads.t1.placement, "retired");
        assert.equal(fake.left(), "");
      } finally {
        fake.remove();
      }
    });
  }

  const setupFailures = [
    ["not running", { models: `say({ error: "no River Pilot daemon answers" }); finish(69);` }, {}, /is not running, or is too old[\s\S]*Ergo, which is paid: REVIEW_BACKEND=pi/],
    ["not signed in", { models: `say({ models: [], errors: [], unavailable: [{ provider: "river", reason: "Sign in to River" }] });` }, {}, /is not signed in[\s\S]*Sign in to River[\s\S]*Ergo, which is paid: REVIEW_BACKEND=pi/],
    ["signed out during the run", { wait: `say({ outcome: "failed", reply: "Sign in to River again." }); settle("failed"); finish(1);` }, {}, /is not signed in/],
    ["refusing to start a thread", { start: `say({ error: "no such folder" }); finish(70);` }, {}, /refused the call[\s\S]*no such folder/],
    ["sending an empty reply", { wait: `settle("idle"); say({ reply: "" }); finish(0);` }, {}, /sent an empty reply/],
    ["printing too much", { wait: `say("x".repeat(33 * 1024 * 1024));` }, {}, /printed more output than/],
    ["printing no model list", { models: `say("hello");` }, {}, /did not list its models/],
    ["without the model", {}, { RIVER_PILOT_MODEL: "river/other" }, /does not offer the model river\/other[\s\S]*DeepSeek-V4\.1-Flash/],
    ["not installed", {}, { RIVER_PILOT_CLI: "/nonexistent/river-pilot" }, /is not installed[\s\S]*Ergo, which is paid: REVIEW_BACKEND=pi/],
    ["an unknown backend", {}, { REVIEW_BACKEND: "river" }, /unknown REVIEW_BACKEND: river/],
  ];
  for (const [name, steps, env, expected] of setupFailures) {
    test(`River Pilot ${name} is reported plainly`, async () => {
      const fake = setup(steps);
      try {
        const run = await review(fake, env);
        assert.equal(run.status, 1);
        assert.equal(run.stdout, "");
        assert.match(run.stderr, expected);
        assert.doesNotMatch(run.stderr, AWS);
        assert.equal(fake.left(), "");
      } finally {
        fake.remove();
      }
    });
  }

  test("a River Pilot reply outside the report format is no review", async () => {
    const fake = setup({ wait: `settle("idle"); say({ outcome: "replied", reply: "All good!" }); finish(0);` });
    try {
      const run = await review(fake);
      assert.equal(run.status, 1);
      assert.equal(run.stdout, "");
      assert.match(run.stderr, /missing review preamble[\s\S]*did not follow the review format/);
      assert.doesNotMatch(run.stderr, AWS);
    } finally {
      fake.remove();
    }
  });

  for (const [name, change, expected] of [
    ["and unreadable file", `require("node:fs").chmodSync(join(repo, "tracked.txt"), 0);`, /your checkout: tracked\.txt/],
    ["and then deleted copy", `writeFileSync(join(repo, "new.txt"), "x"); require("node:fs").rmSync(join(cwd, ".."), { recursive: true });`, /your checkout: new\.txt[\s\S]*review copy: it cannot be read/],
    ["copy", `writeFileSync(join(cwd, "tracked.txt"), "three\\n");`, /review copy: head\/tracked\.txt/],
    ["checkout", `writeFileSync(join(repo, "new.txt"), "x");`, /your checkout: new\.txt/],
    ["checkout without its .git", `require("node:fs").rmSync(join(repo, ".git"), { recursive: true });`, /your checkout: it cannot be read/],
    ["file name with terminal codes", `writeFileSync(join(repo, "a\\u001b[2Jb"), "");`, /your checkout: a\\x1b\[2Jb/],
    ["branch at the same commit", `git("checkout", "-q", "-b", "other");`, /your checkout: \.git\/HEAD/],
    ["index flag", `git("update-index", "--assume-unchanged", "tracked.txt");`, /your checkout: \.git\/index/],
  ]) {
    test(`a changed ${name} fails the run and prints no review`, async () => {
      const fake = setup({ wait: change });
      try {
        const run = await review(fake);
        assert.equal(run.status, 1);
        assert.equal(run.stdout, "");
        assert.match(run.stderr, expected);
      } finally {
        fake.remove();
      }
    });
  }

  for (const [when, steps] of [
    ["waits", { wait: `writeFileSync(join(repo, "new.txt"), "x"); setInterval(() => {}, 1000); return;` }],
    ["starts", { start: `writeFileSync(join(repo, "new.txt"), "x"); sleep(4000);` }],
  ]) {
    test(`an interrupt while a thread ${when} stops it, names a changed file and removes the copy`, async () => {
      const fake = setup(steps);
      try {
        const child = spawn(process.execPath, [localReview, "--base", "HEAD"], {
          cwd: fake.repo, env: fake.env, stdio: ["ignore", "ignore", "pipe"],
        });
        let stderr = "";
        child.stderr.on("data", (data) => { stderr += data; });
        const closed = new Promise((resolve) => child.on("close", resolve));
        for (let tries = 0; tries < 400 && !existsSync(join(fake.repo, "new.txt")); tries += 1) {
          await new Promise((resolve) => setTimeout(resolve, 50));
        }
        child.kill("SIGINT");
        assert.equal(await closed, 130);
        const { t1 } = fake.state().threads;
        assert.equal(t1.stopped, true);
        assert.equal(t1.placement, "retired");
        assert.match(stderr, /your checkout: new\.txt/);
        assert.doesNotMatch(stderr, /SIGKILL/);
        assert.equal(fake.left(), "");
      } finally {
        fake.remove();
      }
    });
  }

  const TIMES_OUT = `{ say({ state: "running" }); finish(3); }`;
  /** A change of two chunks. */
  const addTwoChunks = (fake) => {
    for (const name of ["a.txt", "b.txt"]) writeFileSync(join(fake.repo, name), "x\n".repeat(4000));
    fake.git("add", "a.txt", "b.txt");
  };

  test("each chunk has its own thread, and one that fails with both models leaves the others alone", async () => {
    const fake = setup({ wait: `if (id !== "t1") ${TIMES_OUT}` });
    try {
      addTwoChunks(fake);
      const run = await review(fake);
      assert.equal(run.status, 0, run.stderr);
      assert.match(run.stdout, /\*\*Finding\*\*[\s\S]*chunk 2 of 2 failed \(timeout\)/);
      assert.match(run.stdout, new RegExp(`model ${RIVER_PILOT_MODEL} \\(chunk 1\\)\\. Cost`));
      assert.match(run.stderr, /finished chunk 1\/2 in [\d.]+s by river\/deepseek/);
      assert.match(run.stderr, /Partial review: chunk\(s\) 2 failed/);
      const { t1, t2, t2b } = fake.state().threads;
      assert.equal(new Set([t1, t2, t2b].map((thread) => thread.title)).size, 3);
      assert.deepEqual([t1.stopped, t1.placement], [undefined, "retired"]);
      for (const thread of [t2, t2b]) assert.deepEqual([thread.stopped, thread.placement], [true, "retired"]);
      assert.deepEqual([t2.model, t2b.model], [RIVER_PILOT_MODEL, RIVER_PILOT_SECOND_MODEL]);
      const waits = fake.state().calls.filter((args) => args[1] === "wait");
      assert.deepEqual(waits.map((args) => [args[2], args.at(-2)]), [["t1", "360"], ["t2", "360"], ["t2b", "900"]]);
    } finally {
      fake.remove();
    }
  });

  test("a chunk that runs out of time is reviewed once more by the second model, one thread at a time", async () => {
    const fake = setup({
      wait: `if (id === "t1") ${TIMES_OUT}`,
    });
    try {
      addTwoChunks(fake);
      const run = await review(fake);
      assert.equal(run.status, 0, run.stderr);
      assert.match(run.stderr, /timed out after 6 minutes \(chunk 1\/2\); reviewing it once more with river\/moonshotai\/Kimi/);
      assert.match(run.stderr, /2 model call\(s\) of at most 16 KiB each, one at a time/);
      assert.match(run.stderr, /across 2 of 2 chunk\(s\), model cost not available\.\n/);
      assert.doesNotMatch(run.stdout + run.stderr, /failed|Partial/);
      assert.match(run.stdout, new RegExp(
        `model ${RIVER_PILOT_SECOND_MODEL} \\(chunk 1\\); model ${RIVER_PILOT_MODEL} \\(chunk 2\\)\\. Cost`,
      ));
      const { calls, threads } = fake.state();
      assert.deepEqual(calls.map((args) => args[1]).filter((name) => ["new", "move"].includes(name)),
        ["new", "move", "new", "move", "new", "move"]);
      assert.equal(threads.t1.stopped, true);
      assert.equal(threads.t2b, undefined);
    } finally {
      fake.remove();
    }
  });

  test("a chunk whose first reply breaks the format is reviewed once more by the second model", async () => {
    const fake = setup({ wait: `if (id === "t1") { settle("idle"); say({ reply: "All good!" }); finish(0); }` });
    try {
      const run = await review(fake);
      assert.equal(run.status, 0, run.stderr);
      assert.match(run.stderr, /missing review preamble\); reviewing it once more/);
      assert.match(run.stdout, new RegExp(`effort high, model ${RIVER_PILOT_SECOND_MODEL} \\(chunk 1\\)\\. Cost`));
    } finally {
      fake.remove();
    }
  });

  test("one app error costs no chunk: the chunk is reviewed again by the same model", async () => {
    // Each chunk meets one app error, and chunk 1 then also runs out of time.
    const fake = setup({ wait: `
      if (id === "t1" || id === "t2") { say({ error: "no River Pilot daemon answers" }); finish(69); }
      if (id === "t1b") ${TIMES_OUT}
    ` });
    try {
      addTwoChunks(fake);
      const run = await review(fake);
      assert.equal(run.status, 0, run.stderr);
      assert.match(run.stderr, /is not running, or is too old \(chunk 2\/2\); reviewing it once more with river\/deepseek/);
      assert.match(run.stderr, /across 2 of 2 chunk\(s\), model cost not available\.\n/);
      const { threads } = fake.state();
      assert.deepEqual(Object.fromEntries(Object.entries(threads).map(([id, { model }]) => [id, model])), {
        t1: RIVER_PILOT_MODEL, t1b: RIVER_PILOT_MODEL, t1c: RIVER_PILOT_SECOND_MODEL,
        t2: RIVER_PILOT_MODEL, t2b: RIVER_PILOT_MODEL,
      });
      assert.equal(new Set(Object.values(threads).map((thread) => thread.title)).size, 5);
    } finally {
      fake.remove();
    }
  });

  test("an app that fails a chunk twice is down, and no other chunk is started", async () => {
    const fake = setup({ wait: `if (id !== "t1") { say({ error: "no River Pilot daemon answers" }); finish(69); }` });
    try {
      addTwoChunks(fake);
      writeFileSync(join(fake.repo, "c.txt"), "x\n".repeat(4000));
      fake.git("add", "c.txt");
      const run = await review(fake);
      assert.equal(run.status, 0, run.stderr);
      assert.match(run.stderr, /Partial review: chunk\(s\) 2, 3 failed/);
      assert.deepEqual(Object.keys(fake.state().threads).sort(), ["t1", "t2", "t2b"]);
    } finally {
      fake.remove();
    }
  });

  test("a failure of the model's service is not sent to the second model", async () => {
    const fake = setup({ wait: `settle("failed"); say({ reply: "over the limit" }); finish(1);` });
    try {
      assert.equal((await review(fake)).status, 1);
      assert.deepEqual(Object.keys(fake.state().threads), ["t1"]);
    } finally {
      fake.remove();
    }
  });

  test("without the second model in the app, the first one has all the time and no retry", async () => {
    const fake = setup({
      models: `say({ models: [{ id: ${JSON.stringify(RIVER_PILOT_MODEL)} }] });`,
      wait: TIMES_OUT,
    });
    try {
      const run = await review(fake);
      assert.equal(run.status, 1);
      assert.match(run.stderr, /timed out after 15 minutes/);
      assert.doesNotMatch(run.stderr, /Kimi/);
      assert.deepEqual(Object.keys(fake.state().threads), ["t1"]);
    } finally {
      fake.remove();
    }
  });

  test("a model set with RIVER_PILOT_MODEL is the only one used", async () => {
    const fake = setup({
      models: `say({ models: [{ id: "river/mine" }, { id: ${JSON.stringify(RIVER_PILOT_SECOND_MODEL)} }] });`,
      wait: TIMES_OUT,
    });
    try {
      const run = await review(fake, { RIVER_PILOT_MODEL: "river/mine" });
      assert.equal(run.status, 1);
      assert.match(run.stderr, /timed out after 15 minutes/);
      assert.doesNotMatch(run.stderr, /Kimi/);
      const { threads } = fake.state();
      assert.deepEqual(Object.keys(threads), ["t1"]);
      assert.equal(threads.t1.model, "river/mine");
    } finally {
      fake.remove();
    }
  });

  test("REVIEW_BACKEND=pi starts Pi and never River Pilot, and river-pilot may be named", async () => {
    const fake = setup();
    try {
      const named = await review(fake, { REVIEW_BACKEND: "river-pilot" });
      assert.equal(named.status, 0, named.stderr);
      const before = fake.state().calls.length;
      const run = await review(fake, { REVIEW_BACKEND: "pi" });
      assert.match(run.stderr, /review model: us\.amazon\.ergo/);
      assert.equal(fake.state().calls.length, before);
    } finally {
      fake.remove();
    }
  });

  test("a thread that cannot be stopped is named and stays active", async () => {
    const fake = setup({ wait: `say({ state: "running" }); finish(3);`, stop: `finish(70);` });
    try {
      const run = await review(fake);
      assert.match(run.stderr, /warning: could not stop and retire/);
      assert.equal(fake.state().threads.t1.placement, "active");
    } finally {
      fake.remove();
    }
  });

  for (const [name, steps] of [
    ["cannot be retired", { move: `say({ error: "no" }); finish(70);` }],
    ["is not listed yet", { start: `say("{}"); finish(0);` }],
  ]) {
    test(`a thread that ${name} is named, so that its person can stop it`, async () => {
      const fake = setup(steps);
      try {
        const run = await review(fake);
        assert.match(run.stderr, /warning: could not stop and retire "Trumpet review \w+ chunk 1 of 1"/);
      } finally {
        fake.remove();
      }
    });
  }

  for (const [name, steps] of [
    ["failed reply", { wait: `settle("failed"); say({ reply: "The model quoted saved-pi-secret here." }); finish(1);` }],
    ["model list", { models: `say({ models: [], unavailable: [{ reason: "The model quoted saved-pi-secret here." }] });` }],
  ]) {
    test(`a credential in a ${name} is not printed`, async () => {
      const fake = setup(steps);
      try {
        writeFileSync(join(fake.temp, "..", "auth.json"), JSON.stringify({ "amazon-bedrock": { key: "saved-pi-secret" } }));
        const run = await review(fake, { PI_CODING_AGENT_DIR: dirname(fake.temp) });
        assert.equal(run.status, 1);
        assert.match(run.stderr, /The model quoted \[redacted\] here\./);
        assert.doesNotMatch(run.stdout + run.stderr, /saved-pi-secret/);
      } finally {
        fake.remove();
      }
    });
  }

  test("a second Ctrl-C does not wait for an app that hangs, and names the thread", async () => {
    const fake = setup({
      wait: "setInterval(() => {}, 1000); return;",
      list: "setTimeout(() => {}, 15_000); return;",
    });
    const called = async (name) => {
      for (let tries = 0; tries < 400 && !fake.state().calls.some((args) => args[1] === name); tries += 1) {
        await new Promise((resolve) => setTimeout(resolve, 50));
      }
    };
    try {
      const child = spawn(process.execPath, [localReview, "--base", "HEAD"], {
        cwd: fake.repo, env: fake.env, stdio: ["ignore", "ignore", "pipe"],
      });
      let stderr = "";
      child.stderr.on("data", (data) => { stderr += data; });
      const closed = new Promise((resolve) => child.on("close", resolve));
      await called("wait");
      child.kill("SIGINT");
      await called("list");
      const second = Date.now();
      child.kill("SIGINT");
      assert.equal(await closed, 130);
      assert.ok(Date.now() - second < 5000);
      assert.match(stderr, /warning: could not stop and retire "Trumpet review \w+ \.\.\."/);
      assert.equal(fake.left(), "");
    } finally {
      fake.remove();
    }
  });

  test("an edit to the checkout while the run is being set up fails it", async () => {
    const fake = setup({ models: `writeFileSync(join(repo, "tracked.txt"), "three\\n"); say({ models: [{ id: ${JSON.stringify(RIVER_PILOT_MODEL)} }] });` });
    try {
      const run = await review(fake);
      assert.equal(run.status, 1);
      assert.match(run.stderr, /your checkout: tracked\.txt/);
    } finally {
      fake.remove();
    }
  });

  test("a failed reply is printed without terminal codes, and may mention signing in", async () => {
    const fake = setup({ wait: `settle("failed"); say({ reply: "\\u001b[2JThe sign-in form loses its redirect." }); finish(1);` });
    try {
      const run = await review(fake);
      assert.match(run.stderr, /could not finish the review\n\\x1b\[2JThe sign-in form/);
      assert.doesNotMatch(run.stderr, /\u001b|is not signed in/);
    } finally {
      fake.remove();
    }
  });

  test("a relative RIVER_PILOT_CLI works", async () => {
    const fake = setup();
    try {
      const run = await review(fake, { RIVER_PILOT_CLI: relative(fake.repo, fake.env.RIVER_PILOT_CLI) });
      assert.equal(run.status, 0, run.stderr);
    } finally {
      fake.remove();
    }
  });

  test("a reply that quotes a credential saved for Pi is no review", async () => {
    const fake = setup({ wait: `settle("idle"); say({ reply: ${JSON.stringify(`${REVIEW}\nsaved-pi-secret`)} }); finish(0);` });
    try {
      writeFileSync(join(fake.temp, "..", "auth.json"), JSON.stringify({ "amazon-bedrock": { key: "saved-pi-secret" } }));
      const run = await review(fake, { PI_CODING_AGENT_DIR: dirname(fake.temp) });
      assert.equal(run.status, 1);
      assert.match(run.stderr, /credential_guard/);
      assert.doesNotMatch(run.stdout + run.stderr, /saved-pi-secret/);
    } finally {
      fake.remove();
    }
  });

  test("a stop while a thread starts never waits for it, and stops it", async () => {
    const fake = setup({ start: "sleep(500);" });
    try {
      const river = await openRiverPilot({ env: fake.env, temp: fake.temp, redact: String, activeChildren: new Set() });
      const reviewing = river.review({ chunk: { index: 0, count: 2 }, prompt: "p", cwd: fake.temp, label: "", model: RIVER_PILOT_MODEL });
      river.abort();
      await assert.rejects(reviewing, /was stopped/);
      const { calls, threads } = fake.state();
      assert.ok(!calls.some((args) => args[1] === "wait"));
      assert.equal(threads.t1.stopped, true);
      assert.equal(threads.t1.placement, "retired");
    } finally {
      fake.remove();
    }
  });

  test("the copy may not be inside a git checkout", async () => {
    const fake = setup();
    try {
      const inside = join(fake.repo, "tmp");
      mkdirSync(inside);
      const run = await review(fake, { TMPDIR: inside });
      assert.equal(run.status, 1);
      assert.match(run.stderr, /is inside a git checkout/);
      assert.ok(!fake.state().calls.length);
    } finally {
      fake.remove();
    }
  });

  test("snapshot sees a changed, added, removed and re-moded file", () => {
    const dir = mkdtempSync(join(tmpdir(), "trumpet-river-snapshot-"));
    try {
      for (const name of ["same", "edited", "removed", "mode"]) writeFileSync(join(dir, name), name);
      const before = snapshot(dir);
      writeFileSync(join(dir, "edited"), "other");
      rmSync(join(dir, "removed"));
      spawnSync("chmod", ["+x", join(dir, "mode")]);
      mkdirSync(join(dir, "added"));
      assert.deepEqual(changedPaths(before, snapshot(dir)), ["added", "edited", "mode", "removed"]);
      assert.ok(existsSync(join(dir, "same")));
      // A name that does not find its file never counts as unchanged.
      const lost = () => snapshot(dir, ["same", "bad\uFFFD"]);
      assert.deepEqual(changedPaths(lost(), lost()), ["bad\uFFFD"]);
      writeFileSync(join(dir, "bad\uFFFD"), "");
      assert.deepEqual(changedPaths(lost(), lost()), []);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
