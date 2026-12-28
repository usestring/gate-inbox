// Gate Inbox's pi extension. The board writes this file under its hooks dir
// with a content-stamped name and loads it into every pi it launches with
// `pi -e <path>`; nothing is written to ~/.pi.
//
// It is deliberately thin. It reports pi's lifecycle to
// `$GATE_INBOX_BIN hook pi <event>` and every decision about what that means
// (which status, when to remove the status file, later which tool calls run)
// is made there, in Go, beside the code Claude Code's hooks already reach.
//
// Outside a session the board launched (no GATE_INBOX_BIN or no status file
// in the environment) it registers nothing and pi runs exactly as it would
// without it.

import { spawn } from "node:child_process";
import { readdirSync, readFileSync } from "node:fs";
import { homedir } from "node:os";
import { basename, join } from "node:path";
import { pathToFileURL } from "node:url";
// A namespace import, not named ones: omp (oh-my-pi) loads pi extensions
// through a compatibility module that lacks some of pi's exports, and a named
// import of a missing one fails the whole extension at link time.
import * as piAgent from "@earendil-works/pi-coding-agent";
import type { BashOperations, ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";

const bin = process.env.GATE_INBOX_BIN ?? "";
const statusFile = process.env.GATE_INBOX_STATUS_FILE ?? "";
// skipPermissions is a launch with its permission prompts off. Every gate in
// this extension stops asking under it; what still holds is what never asks:
// the sandbox around bash, and the OS confinement around the whole session.
const skipPermissions = process.env.GATE_INBOX_SKIP_PERMISSIONS === "1";

// onPi is false under omp, pi's fork, which runs this extension without
// registerMcpServer and without the events pi raises when a run settles, a
// dialog opens or closes, or a prompt's system sections are built. Each place
// that relies on one of those says what it does under omp instead.
let onPi = true;

// hookTimeoutMs bounds one hook call. A hook that hangs must never hold pi
// up: the call is killed and answers undefined, as a failed one does.
const hookTimeoutMs = 5000;

// runHook runs `$GATE_INBOX_BIN hook pi <verb>` with payload as JSON on
// stdin and answers its stdout parsed as JSON. Every failure (no binary, a
// non-zero exit, a timeout, output that is not JSON) answers undefined, so a
// caller treats it as "the board said nothing". A gate built on it (the
// PreToolUse call) must read undefined as its fail-closed answer.
function runHook(verb: string, payload: unknown, timeoutMs = hookTimeoutMs): Promise<unknown> {
  return runBin(["hook", "pi", verb], payload, timeoutMs);
}

// runClaudeHook runs one of the `$GATE_INBOX_BIN hook <verb>` commands the
// board's Claude Code hooks run, on the same payload Claude Code sends, so a
// pi session gets the very note a claude one does.
function runClaudeHook(verb: string, payload: unknown): Promise<unknown> {
  return runBin(["hook", verb], payload, hookTimeoutMs);
}

function runBin(args: string[], payload: unknown, timeoutMs: number): Promise<unknown> {
  return new Promise((resolve) => {
    if (!bin) {
      resolve(undefined);
      return;
    }
    let settled = false;
    const done = (value: unknown) => {
      if (!settled) {
        settled = true;
        resolve(value);
      }
    };
    let child;
    try {
      child = spawn(bin, args, { stdio: ["pipe", "pipe", "ignore"] });
    } catch {
      done(undefined);
      return;
    }
    const timer = setTimeout(() => {
      child.kill("SIGKILL");
      done(undefined);
    }, timeoutMs);
    let out = "";
    child.stdout.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => {
      out += chunk;
    });
    child.on("error", () => {
      clearTimeout(timer);
      done(undefined);
    });
    child.on("close", (code: number | null) => {
      clearTimeout(timer);
      if (code !== 0 || out.trim() === "") {
        done(undefined);
        return;
      }
      try {
        done(JSON.parse(out));
      } catch {
        done(undefined);
      }
    });
    child.stdin.on("error", () => {});
    child.stdin.end(JSON.stringify(payload ?? {}));
  });
}

// Status events run one at a time, in the order pi raised them: two hook
// processes racing on the status file could log agent_settled before the
// agent_start it follows. The queue also lets session_shutdown wait for
// every event before it, so the file is gone before pi exits.
let queue: Promise<unknown> = Promise.resolve();

function report(event: string, fields: Record<string, unknown> = {}): Promise<unknown> {
  queue = queue.then(() => runHook(event, { event, ...fields })).catch(() => undefined);
  return queue;
}

// endedInError reads an agent_end's messages for the assistant's last stop
// reason. Only an error is reported; a retry that follows starts the run
// again and the next agent_start says so.
function endedInError(messages: unknown): boolean {
  if (!Array.isArray(messages)) return false;
  for (let i = messages.length - 1; i >= 0; i--) {
    const message = messages[i] as { role?: string; stopReason?: string } | undefined;
    if (message?.role === "assistant") return message.stopReason === "error";
  }
  return false;
}

// The board's MCP server, under the name Claude Code knows it by. Pi turns
// every character of a tool name other than letters, digits and _ into _,
// so its tools reach the model as mcp__gate_inbox__*; the steering names
// them by their bare names (report_status, rename), which read the same in
// both.
const mcpServer = "gate-inbox";
const renameTool = `mcp__${mcpServer.replace(/[^A-Za-z0-9_]/g, "_")}__rename`;
// omp reaches the server through the plugin the launch gives it (Go:
// piext.OmpToolPrefix) and spells the tool its own way.
const ompRenameTool = "mcp__gate_inbox_board_rename";

type McpServerConfig = Parameters<ExtensionAPI["registerMcpServer"]>[1];

// mcpConfigFile is the launch's MCP config for this session (Go:
// piext.MCPConfigEnv), in the mcpServers shape Claude Code reads: the
// shared server with this session's caller token, or a server of its own.
const mcpConfigFile = process.env.GATE_INBOX_MCP_CONFIG ?? "";

// boardServerConfig turns the launch's mcpServers entry into what
// pi.registerMcpServer takes.
function boardServerConfig(): McpServerConfig {
  const parsed = JSON.parse(readFileSync(mcpConfigFile, "utf8")) as {
    mcpServers?: Record<string, ClaudeServerEntry>;
  };
  const entry = parsed.mcpServers?.[mcpServer];
  if (!entry) throw new Error(`${mcpConfigFile} has no ${mcpServer} server`);
  return piServerConfig(mcpServer, entry, "Gate Inbox board: sessions, status, permissions", "direct");
}

// piServerConfig turns a Claude Code mcpServers entry into what
// pi.registerMcpServer takes. The shapes match but for the timeout, which
// Claude Code reads in milliseconds and pi in seconds. Exposure is how the
// model reaches the server's tools: "direct" declares every one on every
// request, "deferred" declares one only once pi's tool_search loads it.
// Either way a call reaches the board's gate under the tool's own name.
function piServerConfig(
  name: string,
  entry: ClaudeServerEntry,
  description: string,
  exposure: "direct" | "deferred",
): McpServerConfig {
  const shared = { exposure, description } as const;
  if (entry.url) {
    const timeout = entry.timeout ? Math.ceil(entry.timeout / 1000) : undefined;
    return { ...shared, url: entry.url, headers: entry.headers, timeout };
  }
  if (!entry.command) throw new Error(`the ${name} server has neither url nor command`);
  return { ...shared, command: entry.command, args: entry.args, env: entry.env, cwd: entry.cwd };
}

// claudeMCPFile holds the MCP servers a Claude Code session in this
// session's directory would connect to (Go: piext.ClaudeMCPEnv), less the
// board's own. It sits in the board's key directory, since an entry can
// carry a credential; this process reads it, and the model's tools cannot.
const claudeMCPFile = process.env.GATE_INBOX_CLAUDE_MCP_CONFIG ?? "";

// claudeMCPPrefixes maps the prefix pi gives a registered Claude Code
// server's tools, mcp__<server>__ with every character outside
// [A-Za-z0-9_] an underscore, back to the server's own name, so the gate
// decides its calls under the names Claude Code's rules use
// (mcp__string-web-access__web_access_fetch, not mcp__string_web_access__...).
const claudeMCPPrefixes = new Map<string, string>();

// registerClaudeServers registers every server in claudeMCPFile and returns
// what could not be registered, one line each. Their tools are deferred, as
// Claude Code defers MCP tools behind its tool search: declared directly, a
// server with hundreds of tools sends megabytes of schemas with every
// request, which can outgrow the model's whole context window on its own,
// and compaction, which shortens only the conversation, cannot recover.
function registerClaudeServers(pi: ExtensionAPI): string[] {
  let servers: Record<string, ClaudeServerEntry> = {};
  try {
    servers = (JSON.parse(readFileSync(claudeMCPFile, "utf8")) as { mcpServers?: Record<string, ClaudeServerEntry> })
      .mcpServers ?? {};
  } catch (err) {
    return [`${claudeMCPFile}: ${err instanceof Error ? err.message : String(err)}`];
  }
  const failed: string[] = [];
  for (const [name, entry] of Object.entries(servers)) {
    try {
      pi.registerMcpServer(name, piServerConfig(name, entry, `${name} (from your Claude Code MCP servers)`, "deferred"));
      claudeMCPPrefixes.set(`mcp__${name.replace(/[^A-Za-z0-9_]/g, "_")}__`, name);
    } catch (err) {
      failed.push(`${name}: ${err instanceof Error ? err.message : String(err)}`);
    }
  }
  return failed;
}

// ClaudeServerEntry is the part of a Claude Code mcpServers entry the
// launch writes; timeout is in milliseconds.
type ClaudeServerEntry = {
  url?: string;
  headers?: Record<string, string>;
  timeout?: number;
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  cwd?: string;
};

// overridingConfigs names the pi config files that define a server under
// the board's name. Pi lets a file-configured server win over one an
// extension registers, and counts - and _ as the same character, so such an
// entry would silently take the board's tools over.
function overridingConfigs(cwd: string): string[] {
  const agentDir = process.env.PI_CODING_AGENT_DIR || join(homedir(), ".pi", "agent");
  const same = (name: string) => name.replace(/-/g, "_") === mcpServer.replace(/-/g, "_");
  const found: string[] = [];
  for (const file of [join(agentDir, "mcp.json"), join(cwd, ".pi", "mcp.json")]) {
    try {
      const parsed = JSON.parse(readFileSync(file, "utf8")) as { mcpServers?: Record<string, unknown> };
      if (Object.keys(parsed.mcpServers ?? {}).some(same)) found.push(file);
    } catch {
      // No file, or one pi will report itself.
    }
  }
  return found;
}

// boardTools gives the session the board's MCP tools and standing
// instructions, and keeps the session's name and the board row's in step.
// Its registration is for this run only; nothing is written to ~/.pi.
function boardTools(pi: ExtensionAPI) {
  let registerError = "";
  if (mcpConfigFile && onPi) {
    try {
      pi.registerMcpServer(mcpServer, boardServerConfig());
    } catch (err) {
      registerError = err instanceof Error ? err.message : String(err);
    }
  }
  const claudeErrors = claudeMCPFile && onPi ? registerClaudeServers(pi) : [];

  // Fetched once a session: the text is the board's, fixed for the build.
  let steering = "";
  // The name last mirrored either way, so the change pi raises for a name
  // the extension set is not sent back as a rename of its own.
  let mirrored: string | undefined;

  pi.on("session_start", async (_event, ctx) => {
    if (registerError) {
      ctx.ui.notify(`Gate Inbox: the board's MCP tools are not registered: ${registerError}`, "error");
    }
    if (claudeErrors.length > 0) {
      ctx.ui.notify(`Gate Inbox: some of your Claude Code MCP servers are not registered: ${claudeErrors.join("; ")}`, "warning");
    }
    const overrides = onPi ? overridingConfigs(ctx.cwd) : [];
    if (overrides.length > 0) {
      ctx.ui.notify(
        `Gate Inbox: ${overrides.join(" and ")} defines a "${mcpServer}" MCP server, which overrides the board's; this session's board tools come from that entry.`,
        "warning",
      );
      await runHook("mcp_override", { sources: overrides });
    }
    mirrored = pi.getSessionName();
    if (!steering) {
      const answer = (await runHook("steering", {})) as { steering?: unknown } | undefined;
      if (typeof answer?.steering === "string") steering = answer.steering;
    }
  });

  pi.on("before_agent_start", async (event) => (steering ? systemSection(event, mcpServer, steering) : undefined));

  // The board's rename names the row; the session's own name follows it,
  // so pi's session list and the board agree.
  pi.on("tool_result", async (event) => {
    if (event.toolName !== (onPi ? renameTool : ompRenameTool) || event.isError) return;
    const name = typeof event.input?.name === "string" ? event.input.name.trim() : "";
    if (!name || name === mirrored) return;
    mirrored = name;
    pi.setSessionName(name);
  });

  // Pi's own /name renames the board row too.
  pi.on("session_info_changed", async (event) => {
    if (!event.name || event.name === mirrored) return;
    mirrored = event.name;
    await runHook("session_info_changed", { name: event.name });
  });
}

// systemSection adds text to the system prompt of the run about to start.
// Under pi it is a named section rather than a rewritten prompt: pi patches
// only a section that changed, so the model's cached prefix survives every
// turn after the first. omp has no sections; it takes the prompt's parts
// back from each handler in turn, and text appended at the end leaves the
// prefix before it cached all the same.
function systemSection(event: any, name: string, text: string): { systemPrompt: string[] } | undefined {
  if (onPi) {
    event.systemPromptOptions.sections[name] = text;
    return undefined;
  }
  return Array.isArray(event.systemPrompt) ? { systemPrompt: [...event.systemPrompt, text] } : undefined;
}

// hookNote reads the model-facing text out of a Claude Code hook answer:
// the context a UserPromptSubmit hook adds, or the reason a Stop hook blocks
// with.
function hookNote(answer: unknown): string {
  const a = answer as { hookSpecificOutput?: { additionalContext?: unknown }; reason?: unknown } | undefined;
  const note = a?.hookSpecificOutput?.additionalContext ?? a?.reason;
  return typeof note === "string" ? note : "";
}

const noteType = "gate-inbox-note";

// sessionNotes gives a pi session the notes Claude Code's prompt and stop
// hooks give a claude one: who a message typed into the session is from,
// checked against its Gate Inbox seal (`hook prompt-submit`), and which of
// the session's children wait on a dialog (`hook child-dialogs`). Each note
// is the Go side's, word for word.
function sessionNotes(pi: ExtensionAPI) {
  // Notes for the run the submitted prompt is about to start.
  let pending: string[] = [];
  let piSession = "";

  pi.on("session_start", async (_event, ctx) => {
    piSession = ctx.sessionManager.getSessionId();
  });

  // The prompt as typed, before pi expands it: the seal is in the text the
  // board pasted, and an expansion could move or drop it.
  pi.on("input", async (event) => {
    if (event.source === "extension") return { action: "continue" };
    const [seal, children] = await Promise.all([
      runClaudeHook("prompt-submit", { hook_event_name: "UserPromptSubmit", session_id: piSession, prompt: event.text }),
      runClaudeHook("child-dialogs", { hook_event_name: "UserPromptSubmit", session_id: piSession }),
    ]);
    const notes = [hookNote(seal), hookNote(children)].filter(Boolean);
    if (notes.length === 0) return { action: "continue" };
    if (event.streamingBehavior) {
      // Typed while a run goes on: the note follows the message into it.
      pi.sendMessage({ customType: noteType, content: notes.join("\n\n"), display: true }, { deliverAs: event.streamingBehavior });
    } else {
      pending = notes;
    }
    return { action: "continue" };
  });

  pi.on("before_agent_start", async (event: any) => {
    // omp names why a run starts rather than what started it.
    const fromUser = onPi ? event.messageType === "user" : event.reason === "prompt";
    if (!fromUser || pending.length === 0) return;
    const content = pending.join("\n\n");
    pending = [];
    return { message: { customType: noteType, content, display: true } };
  });

  // Claude Code's Stop hook can keep a turn going with a reason; pi's last
  // chance to do the same is agent_before_settle, which may append a message
  // and ask for one more provider request. turn_end would fire after every
  // tool round, not once the run is over.
  const stopNote = async () => hookNote(await runClaudeHook("child-dialogs", { hook_event_name: "Stop", session_id: piSession }));
  pi.on("agent_before_settle", async (event) => {
    const note = await stopNote();
    if (!note) return;
    return {
      entries: [...event.entries, { type: "custom_message", customType: noteType, content: note, display: true }],
      continue: true,
    };
  });
  // omp has no agent_before_settle; once its run ends, the note starts the
  // next one.
  if (!onPi) {
    pi.on("agent_end", async () => {
      const note = await stopNote();
      if (note) pi.sendMessage({ customType: noteType, content: note, display: true }, { triggerTurn: true });
    });
  }
}

// pluginDir is the board's Claude Code plugin (Go: piext.PluginDirEnv).
const pluginDir = process.env.GATE_INBOX_PLUGIN_DIR ?? "";

// commandTimeoutMs bounds one shell line a command template runs.
const commandTimeoutMs = 30000;

// runShell runs one line of a command template with sh and answers what it
// printed, its errors included, as Claude Code puts a !`command` line's
// output into the prompt.
function runShell(line: string, cwd: string): Promise<string> {
  return new Promise((resolve) => {
    let out = "";
    let child;
    try {
      child = spawn("sh", ["-c", line], { cwd, stdio: ["ignore", "pipe", "pipe"] });
    } catch (err) {
      resolve(`(could not run: ${err instanceof Error ? err.message : String(err)})`);
      return;
    }
    const timer = setTimeout(() => child.kill("SIGKILL"), commandTimeoutMs);
    child.stdout.setEncoding("utf8");
    child.stderr.setEncoding("utf8");
    child.stdout.on("data", (chunk: string) => (out += chunk));
    child.stderr.on("data", (chunk: string) => (out += chunk));
    child.on("error", (err: Error) => {
      clearTimeout(timer);
      resolve(`(could not run: ${err.message})`);
    });
    child.on("close", () => {
      clearTimeout(timer);
      resolve(out.trimEnd());
    });
  });
}

// commandTemplate splits a Claude Code command file into its frontmatter
// description and its body.
function commandTemplate(file: string): { description: string; body: string } {
  const text = readFileSync(file, "utf8");
  const match = /^---\n([\s\S]*?)\n---\n?/.exec(text);
  const front = match?.[1] ?? "";
  const description = /^description:\s*(.*)$/m.exec(front)?.[1]?.trim() ?? "";
  return { description, body: match ? text.slice(match[0].length) : text };
}

// expandTemplate does what Claude Code does to a command body: $ARGUMENTS
// becomes the arguments, and each !`command` line becomes its output.
async function expandTemplate(body: string, args: string, cwd: string): Promise<string> {
  const lines = body.replaceAll("$ARGUMENTS", args).split("\n");
  const expanded = await Promise.all(
    lines.map((line) => {
      const shell = /^!`(.+)`\s*$/.exec(line);
      return shell ? runShell(shell[1], cwd) : Promise.resolve(line);
    }),
  );
  return expanded.join("\n").trim();
}

// boardSkills offers a pi session the board's skills and slash commands from
// the plugin a claude launch loads, so the two CLIs read one copy: skills/
// through resources_discover (as /skill:<name>), and each commands/<name>.md
// as /<name>, expanded the way Claude Code expands it and sent as the prompt.
function boardSkills(pi: ExtensionAPI) {
  if (!pluginDir) return;
  pi.on("resources_discover", async () => ({ skillPaths: [join(pluginDir, "skills")] }));

  let files: string[] = [];
  try {
    files = readdirSync(join(pluginDir, "commands")).filter((f) => f.endsWith(".md"));
  } catch {
    return;
  }
  for (const file of files) {
    const path = join(pluginDir, "commands", file);
    let template;
    try {
      template = commandTemplate(path);
    } catch {
      continue;
    }
    const { description, body } = template;
    pi.registerCommand(basename(file, ".md"), {
      description,
      handler: async (args, ctx) => {
        const prompt = await expandTemplate(body, args.trim(), ctx.cwd);
        if (ctx.isIdle()) pi.sendUserMessage(prompt);
        else pi.sendUserMessage(prompt, { deliverAs: "followUp" });
      },
    });
  }
}

// ompWithheld are omp's own tools a board session goes without. ask draws a
// question the board cannot read or answer, where AskUserQuestion draws one
// it can. eval runs code outside the sandbox the board's bash runs in, and so
// does task: omp gives the subagents it starts none of an extension's tools,
// so their bash is omp's own.
const ompWithheld = new Set(["ask", "eval", "task"]);

// ompActiveTools makes omp's active tools the active ones plus every MCP
// tool registered so far, less ompWithheld, and leaves them alone when that
// is what they already are.
async function ompActiveTools(pi: ExtensionAPI) {
  const active = pi.getActiveTools();
  const mcp = pi
    .getAllTools()
    .map((t) => t.name)
    .filter((name) => name.startsWith("mcp__"));
  const want = [...new Set([...active, ...mcp])].filter((name) => !ompWithheld.has(name));
  if (want.length === active.length && want.every((name) => active.includes(name))) return;
  await pi.setActiveTools(want);
}

// boardProvider registers the provider a session launched on one runs on
// (GATE_INBOX_PI_PROVIDER, written by the board's provider wiring): a name
// and a config in the models.json provider shape, whose apiKey reads the key
// from the session's environment. Registering it here, for this run only,
// leaves the operator's own models.json, logins and settings as they are.
// The board puts "--model <provider>/<model>" on the command line, so the
// session starts on it. A value that is not that JSON registers nothing.
function boardProvider(pi: ExtensionAPI) {
  const raw = process.env.GATE_INBOX_PI_PROVIDER ?? "";
  if (!raw) return;
  let provider: { name?: unknown; config?: unknown };
  try {
    provider = JSON.parse(raw);
  } catch {
    return;
  }
  if (typeof provider.name !== "string" || !provider.name || typeof provider.config !== "object" || !provider.config) return;
  const register = (pi as { registerProvider?: (name: string, config: unknown) => void }).registerProvider;
  if (typeof register !== "function") return;
  register.call(pi, provider.name, provider.config);
  providerSessionHeader(pi, provider.name);
}

// providerSessionHeader sends the conversation's id with every request to the
// board's provider, so an endpoint that keeps a conversation on one upstream
// account can tell the conversation's turns apart from another's. pi sends no
// session id of its own on the Anthropic wire; its OpenAI wires send
// session-id, which is left alone. The id is pi's own, so /new starts a new
// conversation there too. omp has no before_provider_headers: the board puts
// a static header in its provider config instead.
function providerSessionHeader(pi: ExtensionAPI, provider: string) {
  pi.on("before_provider_headers" as never, (event: { headers: Record<string, string | null> }, ctx: any) => {
    const model = ctx?.model;
    if (model && typeof model.provider === "string" && model.provider !== provider) return;
    const names = Object.keys(event.headers).map((name) => name.toLowerCase());
    if (names.includes("x-session-id") || names.includes("session-id")) return;
    const id = ctx?.sessionManager?.getSessionId?.();
    if (typeof id === "string" && id) event.headers["x-session-id"] = id;
  });
}

export default function gateInbox(pi: ExtensionAPI) {
  if (!bin || !statusFile) return;
  onPi = typeof (pi as { registerMcpServer?: unknown }).registerMcpServer === "function";
  boardProvider(pi);
  boardTools(pi);
  sessionNotes(pi);
  boardSkills(pi);
  askUserQuestion(pi);
  sandboxedBash(pi);

  pi.on("session_start", async (event, ctx) => {
    if (!onPi) await ompActiveTools(pi);
    await report("session_start", { reason: event.reason, cwd: ctx.cwd, session_id: ctx.sessionManager.getSessionId() });
  });
  // Again before every run, for the MCP servers that connected since: once
  // an extension has set omp's active tools, omp stops turning on the tools
  // of a server that connects later, which left a slower server's tools (an
  // http one's, or the board's own) out of the session.
  pi.on("before_agent_start", async () => {
    if (!onPi) await ompActiveTools(pi);
  });
  pi.on("agent_start", async () => {
    await report("agent_start");
  });
  pi.on("agent_end", async (event) => {
    await report("agent_end", { errored: endedInError(event.messages) });
    // omp raises no agent_settled: its run is over at agent_end.
    if (!onPi) await report("agent_settled", { aborted: false });
  });
  // omp's own approval prompt, which its approval mode or a tool's policy
  // raises, is a dialog the board must hold the session's keys for.
  pi.on("tool_approval_requested" as never, async () => {
    await report("ui_prompt_start", { kind: "approval" });
  });
  pi.on("tool_approval_resolved" as never, async (_event: unknown, ctx: { isIdle(): boolean }) => {
    await report("ui_prompt_end", { idle: ctx.isIdle() });
  });
  pi.on("agent_settled", async (event) => {
    await report("agent_settled", { aborted: event.aborted === true });
  });
  // pi does not await these before drawing or closing the dialog, so the
  // queue, not the handler, keeps them in order.
  pi.on("ui_prompt_start", async (event) => {
    await report("ui_prompt_start", { kind: event.kind });
  });
  pi.on("ui_prompt_end", async (_event, ctx) => {
    await report("ui_prompt_end", { idle: ctx.isIdle() });
  });
  pi.on("session_shutdown", async (event, ctx) => {
    await report("session_shutdown", { reason: event.reason, cwd: ctx.cwd });
  });
  registerToolGate(pi);
}

// gateTimeoutMs bounds one PreToolUse decision. It is longer than a status
// event's: the merge gate asks GitHub, and the answer is worth waiting for.
const gateTimeoutMs = 30000;

type GateDecision = {
  permissionDecision: "allow" | "deny" | "ask";
  reason?: string;
  tool?: string;
  ruleSuggestion?: string;
  title?: string;
  block?: string;
  // runOutside is the board's answer that the operator's
  // sandbox.excludedCommands cover every command on an allowed Bash call, so
  // Claude Code would run it outside its own sandbox. The bash tool below
  // reads it, by tool call id, and runs that call uncontained.
  runOutside?: boolean;
};

// decide asks `hook pi PreToolUse` about one call. Anything but a
// well-formed answer, including no answer at all, is "ask": the gate fails
// closed, never open.
async function decide(payload: Record<string, unknown>): Promise<GateDecision> {
  const answer = (await runHook("PreToolUse", payload, gateTimeoutMs)) as Partial<GateDecision> | undefined;
  const verdict = answer?.permissionDecision;
  if (verdict === "allow" || verdict === "deny" || verdict === "ask") {
    return answer as GateDecision;
  }
  return { permissionDecision: "ask", reason: "Gate Inbox did not answer" };
}

// runOutsideCalls holds the tool call ids the board allowed and said to run
// outside the sandbox, until the bash tool for that call takes one. Only the
// positive answer is kept, so a denied, asked or cancelled call leaves
// nothing behind, and one the bash tool never runs is dropped at the limit.
const runOutsideCalls = new Set<string>();
const runOutsideLimit = 256;

function rememberRunOutside(id: string) {
  if (runOutsideCalls.size >= runOutsideLimit) {
    const oldest = runOutsideCalls.values().next().value;
    if (oldest !== undefined) runOutsideCalls.delete(oldest);
  }
  runOutsideCalls.add(id);
}

// registerToolGate holds every tool call until the board decides it. The
// decision is the board's, in Go; this only carries the call there and the
// answer back.
function registerToolGate(pi: ExtensionAPI) {
  pi.on("tool_call", async (event, ctx) => {
    const tool = pi.getAllTools().find((t) => t.name === event.toolName);
    const d = await decide({
      tool_name: event.toolName,
      tool_input: event.input,
      cwd: ctx.cwd,
      tool_use_id: event.toolCallId,
      read_only: tool?.annotations?.readOnlyHint === true,
      // omp's name for an MCP tool joins server and tool with one
      // underscore, which the gate cannot split back; its registration
      // names both, and the gate decides the call under Claude Code's name.
      ...mcpOrigin(tool, event.toolName),
      // Only omp has xd:// devices; the gate exempts one only for omp.
      ...(onPi ? {} : { omp: true }),
      ...userMessages(ctx.sessionManager.getBranch()),
    });
    if (ctx.signal?.aborted) return { block: true, reason: "cancelled" };
    if (d.permissionDecision === "allow") {
      if (d.runOutside === true) rememberRunOutside(event.toolCallId);
      return undefined;
    }
    if (d.permissionDecision === "deny") {
      return { block: true, reason: `Gate Inbox refused this call: ${d.reason ?? "denied"}` };
    }
    return askUser(d, event.toolCallId, ctx);
  });
}

// mcpOrigin is the server and tool an MCP tool's registration names, as the
// gate reads them: omp's for every MCP tool, the extension's own for a pi
// session's Claude Code servers; nothing for any other tool.
function mcpOrigin(tool: unknown, name: string): { mcp_server?: string; mcp_tool?: string } {
  const t = tool as { mcpServerName?: unknown; mcpToolName?: unknown } | undefined;
  if (typeof t?.mcpServerName === "string" && typeof t?.mcpToolName === "string") {
    return { mcp_server: t.mcpServerName, mcp_tool: t.mcpToolName };
  }
  // pi's name for a Claude Code server's tool lost the server's spelling;
  // the registration above kept it. The longest prefix wins, so server a's
  // prefix never claims a tool of server a__b.
  let match = "";
  for (const prefix of claudeMCPPrefixes.keys()) {
    if (name.startsWith(prefix) && prefix.length > match.length) match = prefix;
  }
  return match ? { mcp_server: claudeMCPPrefixes.get(match), mcp_tool: name.slice(match.length) } : {};
}

// BOARD_WRAPPED opens a body the board wrapped: another agent's <gi-NONCE>,
// a board notice's <gi-notice-NONCE> or an extension's <gi-ext-NONCE>
// (band.Wrapped in Go). Older transcripts hold the fences matched beside it.
const BOARD_WRAPPED = /<gi-(?:notice-|ext-)?[A-Z2-7]{8}>/;

// userMessages is the session's first user message and its latest three,
// which auto mode shows the classifier as what the user asked for, and how
// many there are, by which the gate's block log tells that the user wrote
// again after a block. The board leaves out any a session or the board
// itself wrote.
function userMessages(entries: unknown[]): { brief?: string; recent?: string[]; user_turns?: number } {
  const texts: string[] = [];
  for (const entry of entries as { type?: string; message?: { role?: string; content?: unknown } }[]) {
    if (entry?.type !== "message" || entry.message?.role !== "user") continue;
    const content = entry.message.content;
    const text =
      typeof content === "string"
        ? content
        : Array.isArray(content)
          ? content.filter((p) => p?.type === "text").map((p) => String(p.text ?? "")).join("\n")
          : "";
    // Agent notices must not displace the user's request from the context window.
    if (BOARD_WRAPPED.test(text) || ["----CROSS-SESSION-MESSAGE-", "----GATE-INBOX-NOTICE-", "----EXTENSION-MESSAGE-"].some((fence) => text.includes(fence))) continue;
    if (text.trim()) texts.push(text.slice(0, 4000));
  }
  return texts.length ? { brief: texts[0], recent: texts.slice(-3), user_turns: texts.length } : {};
}

type Answer = { choice: "yes" | "always" | "no" | "cancel"; reason?: string };

// askUser puts a call the board asks about to the person at the pane, in a
// dialog drawn the way Claude Code draws its permission prompt, so the
// board reads it as one (guarded: never answered on the board's own say).
// Before it draws, the call is recorded whole, so a command the pane wraps
// still reads back exactly on the board.
async function askUser(
  d: GateDecision,
  toolUseId: string,
  ctx: DialogContext & { hasUI: boolean; cwd: string; signal?: AbortSignal },
): Promise<{ block: true; reason: string } | undefined> {
  const title = d.title || d.tool || "Tool use";
  const block = d.block || "";
  if (!ctx.hasUI) {
    return { block: true, reason: `This call needs approval and this session has no screen to ask on: ${d.reason ?? ""}` };
  }
  await runHook("permission-pending", {
    tool: d.tool,
    title,
    block,
    cwd: ctx.cwd,
    reason: d.reason,
    ruleSuggestion: d.ruleSuggestion,
    tool_use_id: toolUseId,
  });
  let answer: Answer = { choice: "cancel" };
  try {
    answer = (await openDialog(
      ctx,
      (_tui: unknown, _theme: unknown, keybindings: Keybindings, done: (a: Answer) => void) =>
        permissionDialog({ title, block, reason: d.reason, suggestion: d.ruleSuggestion }, keybindings, done, ctx.signal),
      { blocked: { kind: "permission", message: title } },
    )) as Answer;
  } finally {
    if (answer?.choice === "always") await runHook("grant-session", { tool_use_id: toolUseId });
    await runHook("permission-resolved", { tool_use_id: toolUseId, choice: answer?.choice ?? "cancel" });
  }
  switch (answer?.choice) {
    case "yes":
    case "always":
      return undefined;
    case "no":
      return {
        block: true,
        reason: answer.reason
          ? `The user refused this call and said: ${answer.reason}`
          : "The user refused this call. Ask them what to do differently before trying something else.",
      };
  }
  return { block: true, reason: "The user cancelled this call. Wait for their instructions." };
}

type Keybindings = { matches(data: string, id: string): boolean };

type DialogContext = { ui: { custom: Function }; isIdle(): boolean };

// openDialog draws one of the extension's dialogs. Pi reports a dialog opening
// and closing itself (ui_prompt_start and ui_prompt_end); omp does not, so
// under omp the extension reports both.
async function openDialog(ctx: DialogContext, factory: Function, options: { blocked: { kind: string; message: string } }): Promise<unknown> {
  if (onPi) return ctx.ui.custom(factory, options);
  await report("ui_prompt_start", { kind: options.blocked.kind });
  try {
    return await ctx.ui.custom(factory, options);
  } finally {
    await report("ui_prompt_end", { idle: ctx.isIdle() });
  }
}

type DialogSpec = { title: string; block: string; reason?: string; suggestion?: string };

// The dialog's legend. "Enter to confirm" with "Esc to cancel" is the
// permission-prompt legend the board's readers know (dialog.approvalLegend).
const permissionLegend = "Enter to confirm · Esc to cancel";

// permissionDialog is the dialog's component: Up/Down and Enter, a choice's
// digit, or Esc. On the "No" choice, typing writes what the person wants
// instead, which goes back to the model.
function permissionDialog(spec: DialogSpec, keys: Keybindings, done: (a: Answer) => void, signal?: AbortSignal) {
  const choices: { label: string; choice: Answer["choice"] }[] = [{ label: "Yes", choice: "yes" }];
  if (spec.suggestion) choices.push({ label: `Yes, and don't ask again for: ${spec.suggestion}`, choice: "always" });
  choices.push({ label: "No, and tell pi what to do differently", choice: "no" });
  let cursor = 0;
  let reason = "";
  let finished = false;
  const finish = (a: Answer) => {
    if (!finished) {
      finished = true;
      done(a);
    }
  };
  signal?.addEventListener("abort", () => finish({ choice: "cancel" }), { once: true });
  const pick = (i: number) => finish({ choice: choices[i].choice, reason: choices[i].choice === "no" ? reason.trim() : undefined });
  return {
    render(width: number): string[] {
      return renderPermission(spec, choices.map((c) => c.label), cursor, reason, width);
    },
    handleInput(data: string): void {
      const onNo = choices[cursor].choice === "no";
      if (keys.matches(data, "tui.select.cancel")) finish({ choice: "cancel" });
      else if (keys.matches(data, "tui.select.up")) cursor = Math.max(0, cursor - 1);
      else if (keys.matches(data, "tui.select.down")) cursor = Math.min(choices.length - 1, cursor + 1);
      else if (keys.matches(data, "tui.select.confirm")) pick(cursor);
      else if (onNo && (data === "\x7f" || data === "\b")) reason = reason.slice(0, -1);
      else if (!(onNo && reason) && /^[1-9]$/.test(data) && Number(data) <= choices.length) pick(Number(data) - 1);
      else if (onNo && data.length === 1 && data >= " ") reason += data;
    },
    invalidate() {},
  };
}

// chunk cuts text into pieces of at most width characters.
function chunk(text: string, width: number): string[] {
  const chars = Array.from(text);
  if (chars.length === 0) return [""];
  const out: string[] = [];
  for (let i = 0; i < chars.length; i += width) out.push(chars.slice(i, i + width).join(""));
  return out;
}

// renderPermission draws the dialog in Claude Code's shape: a rule as its top
// edge, the title, the call behind a gutter, why the board asks, the
// question, numbered choices with the marker, and the legend. Every line fits
// width; the gutter block wraps rather than truncates, so the whole command
// is on screen.
function renderPermission(spec: DialogSpec, labels: string[], cursor: number, reason: string, width: number): string[] {
  const w = Math.max(20, width - 1);
  const lines = ["─".repeat(w), ` ${spec.title}`, ""];
  for (const row of (spec.block || "").split("\n")) {
    for (const part of chunk(row, w - 4)) lines.push(` │ ${part}`);
  }
  lines.push("");
  if (spec.reason) for (const part of chunk(`Gate Inbox asks because ${spec.reason}`, w - 1)) lines.push(` ${part}`);
  lines.push(" Do you want to proceed?");
  labels.forEach((label, i) => {
    const head = `${i === cursor ? " ❯ " : "   "}${i + 1}. `;
    const text = i === labels.length - 1 && reason ? `${label}: ${reason}` : label;
    const pad = " ".repeat(Array.from(head).length);
    chunk(text, w - pad.length).forEach((part, j) => lines.push(j === 0 ? head + part : pad + part));
  });
  lines.push("", ` ${permissionLegend}`);
  return lines.map((line) => (Array.from(line).length > w ? Array.from(line).slice(0, w).join("") : line));
}

// ---- AskUserQuestion ----
//
// Pi has no question tool of its own. This one takes Claude Code's schema
// and draws Claude Code's question dialog, row for row, so everything the
// board already does with a claude child's question applies to a pi child's
// unchanged: read_session reads it, a parent relays it, answer_session keys
// it, and an Approval-headed question only takes a relayed answer. Its call
// goes through `hook ask-pending` before the dialog draws and `hook
// ask-answered` after, with the payloads Claude Code's own hooks send.

type AskOption = { label: string; description?: string; preview?: string };
type AskQuestion = { question: string; header: string; options: AskOption[]; multiSelect?: boolean };

const askParameters = {
  type: "object",
  properties: {
    questions: {
      type: "array",
      minItems: 1,
      maxItems: 4,
      description: "Questions to ask the user (1-4 questions)",
      items: {
        type: "object",
        properties: {
          question: {
            type: "string",
            description: "The complete question to ask the user. Should be clear, specific, and end with a question mark.",
          },
          header: { type: "string", description: "Very short label displayed as a chip/tag (max 12 chars)." },
          options: {
            type: "array",
            minItems: 2,
            maxItems: 4,
            description: "The available choices. Each should be a distinct, mutually exclusive choice; the user can always type their own answer instead.",
            items: {
              type: "object",
              properties: {
                label: { type: "string", description: "The display text for this option (1-5 words)." },
                description: { type: "string", description: "What this option means or what will happen if chosen." },
                preview: { type: "string", description: "Optional content shown while the option is focused, such as a code snippet or mockup." },
              },
              required: ["label", "description"],
            },
          },
          multiSelect: { type: "boolean", default: false, description: "Allow more than one option to be selected." },
        },
        required: ["question", "header", "options", "multiSelect"],
      },
    },
  },
  required: ["questions"],
};

// askTimeoutMs bounds `hook ask-pending`. It can hold the call while a gate
// channel consumer answers it, for up to 50 seconds (gatechannel.MaxHold);
// a hold cut short only means the dialog draws.
const askTimeoutMs = 60000;

type AskOutcome =
  | { kind: "answered"; answers: Record<string, string> }
  | { kind: "chat" }
  | { kind: "cancel" };

type AskDetails = { questions: AskQuestion[]; answers?: Record<string, string>; outcome: AskOutcome["kind"] | "declined" };

function askUserQuestion(pi: ExtensionAPI) {
  // The approval note a spawned claude child gets from its SessionStart
  // hook. It tells the child to ask with this tool, so it is given here,
  // beside the tool, as a system prompt section.
  let childNote = "";
  pi.on("session_start", async () => {
    childNote = hookNote(await runClaudeHook("session-start", { hook_event_name: "SessionStart" }));
  });
  pi.on("before_agent_start", async (event) => (childNote ? systemSection(event, "gate-inbox-child", childNote) : undefined));

  pi.registerTool({
    name: "AskUserQuestion",
    label: "AskUserQuestion",
    description:
      "Ask the user 1-4 multiple-choice questions and wait for their answers. Use it to settle ambiguous " +
      "instructions, get their preferences or decisions, and ask for approval of an action (header " +
      '"Approval"). The user can always type an answer of their own instead of an option.',
    // omp registers a tool only with a schema its Type builder made, and
    // mounts an extension's tool behind an xd:// device unless it is
    // essential; this one is offered as Claude Code offers it, by name.
    parameters: (onPi ? askParameters : Type.Unsafe(askParameters)) as never,
    ...(onPi ? {} : { loadMode: "essential" }),
    async execute(toolCallId: string, params: { questions: AskQuestion[] }, signal: AbortSignal | undefined, _onUpdate: unknown, ctx: any) {
      const questions = params.questions;
      const hookInput = { tool_name: "AskUserQuestion", tool_use_id: toolCallId, tool_input: { questions } };
      const held = (await runBin(["hook", "ask-pending"], { hook_event_name: "PreToolUse", ...hookInput }, askTimeoutMs)) as
        | { hookSpecificOutput?: { permissionDecision?: string; permissionDecisionReason?: string; updatedInput?: { answers?: Record<string, string> } } }
        | undefined;
      let outcome: AskOutcome = { kind: "cancel" };
      let declined = "";
      try {
        const decision = held?.hookSpecificOutput;
        if (decision?.permissionDecision === "allow" && decision.updatedInput?.answers) {
          outcome = { kind: "answered", answers: decision.updatedInput.answers };
        } else if (decision?.permissionDecision === "deny") {
          declined = decision.permissionDecisionReason || "The user declined to answer.";
        } else if (!ctx.hasUI) {
          return askResult("This session has no screen to ask the user on, so the question was not asked.", { questions, outcome: "cancel" });
        } else {
          outcome = (await openDialog(
            ctx,
            (_tui: unknown, _theme: unknown, keybindings: Keybindings, done: (o: AskOutcome) => void) =>
              askDialog(questions, keybindings, done, signal),
            { blocked: { kind: "question", message: questions[0]?.header || "Question" } },
          )) as AskOutcome;
        }
      } finally {
        await runHook("ask_resolved", { tool_use_id: toolCallId });
      }
      if (declined) return askResult(declined, { questions, outcome: "declined" });
      if (outcome?.kind === "chat") {
        return askResult(
          "The user wants to talk this over rather than pick an answer. Ask them in plain words what they have in mind.",
          { questions, outcome: "chat" },
        );
      }
      if (outcome?.kind !== "answered") {
        return askResult("The user cancelled the question without answering. Wait for their instructions.", { questions, outcome: "cancel" });
      }
      // Who keyed the answer: a parent agent's answer is marked as not the
      // user's, for the model as for Claude Code's classifier.
      const provenance = (await runClaudeHook("ask-answered", { hook_event_name: "PostToolUse", ...hookInput })) as
        | { hookSpecificOutput?: { classifierContext?: unknown } }
        | undefined;
      const note = provenance?.hookSpecificOutput?.classifierContext;
      const listed = Object.entries(outcome.answers).map(([q, a]) => `"${q}"="${a}"`).join(", ");
      const text =
        `User has answered your questions: ${listed}. You can now continue with the user's answers in mind.` +
        (typeof note === "string" && note ? `\n\n${note}` : "");
      return askResult(text, { questions, answers: outcome.answers, outcome: "answered" });
    },
    renderResult(result: { details?: AskDetails; content?: { type: string; text?: string }[] }) {
      return { render: (width: number) => renderAnswered(result, width), invalidate() {} };
    },
  } as never);
}

function askResult(text: string, details: AskDetails) {
  return { content: [{ type: "text", text }], details };
}

// renderAnswered is the record Claude Code prints once its dialog closes,
// under pi's name, which the board reads an answer back from
// (dialog.ParseAnswered).
function renderAnswered(result: { details?: AskDetails; content?: { type: string; text?: string }[] }, width: number): string[] {
  const d = result.details;
  const w = Math.max(20, width - 1);
  if (!d?.answers) {
    const text = result.content?.find((c) => c.type === "text")?.text ?? "";
    return wrapWords(text, w);
  }
  const lines = ["User answered pi's questions:"];
  // A pair too long for one line puts the answer on its own, under an
  // arrow, as Claude Code does.
  Object.entries(d.answers).forEach(([q, a], i) => {
    const head = i === 0 ? "  ⎿  · " : "     · ";
    const pair = `${q} → ${a}`;
    if (Array.from(pair).length <= w - head.length) {
      lines.push(head + pair);
      return;
    }
    wrapWords(q, w - head.length).forEach((part, j) => lines.push((j === 0 ? head : "       ") + part));
    wrapWords(`→ ${a}`, w - 5).forEach((part) => lines.push("     " + part));
  });
  return lines;
}

// visibleLength is a line's width on screen: escapes take none.
function visibleLength(line: string): number {
  return Array.from(line.replace(/\x1b\[[0-9;:]*m/g, "")).length;
}

// wrapWords wraps text at spaces into lines of at most width, breaking a
// word only when it is wider than a whole line, as Claude Code does.
function wrapWords(text: string, width: number): string[] {
  const out: string[] = [];
  for (const paragraph of text.split("\n")) {
    let line = "";
    for (const word of paragraph.split(/ +/)) {
      if (!word) continue;
      const pieces = Array.from(word).length > width ? chunk(word, width) : [word];
      for (const piece of pieces) {
        if (!line) line = piece;
        else if (Array.from(line).length + 1 + Array.from(piece).length <= width) line += " " + piece;
        else {
          out.push(line);
          line = piece;
        }
      }
    }
    out.push(line);
  }
  return out;
}

type AskRow = { kind: "option"; index: number } | { kind: "free" } | { kind: "submit" } | { kind: "chat" };

type AskState = { cursor: number; ticked: Set<number>; typed: string; answer?: string; picked?: number };

// The legend Claude Code draws under a question; dialog.askLegend reads it.
const askLegendSingle = "Enter to select · ↑/↓ to navigate · Esc to cancel";
const askLegendTabs = "Enter to select · Tab/Arrow keys to navigate · Esc to cancel";

// The background the shown tab is drawn on: it is the only thing that marks
// which tab is shown (dialog.ParseStepper), as in Claude Code.
const tabOn = "\x1b[38;5;16m\x1b[48;5;153m";
const tabOff = "\x1b[39m\x1b[49m";

function askRows(q: AskQuestion): AskRow[] {
  const rows: AskRow[] = q.options.map((_, index) => ({ kind: "option", index }));
  rows.push({ kind: "free" });
  if (q.multiSelect) rows.push({ kind: "submit" });
  rows.push({ kind: "chat" });
  return rows;
}

// askNumber is the number a row is drawn with; Submit has none.
function askNumber(q: AskQuestion, row: AskRow): number {
  switch (row.kind) {
    case "option":
      return row.index + 1;
    case "free":
      return q.options.length + 1;
    case "chat":
      return q.options.length + 2;
  }
  return 0;
}

// pasted is the text of a bracketed paste, or of typed characters, with
// line breaks read as spaces; undefined for a key that is not text.
function pasted(data: string): string | undefined {
  let text = data;
  if (text.startsWith("\x1b[200~")) text = text.slice(6).replace(/\x1b\[201~$/, "");
  else if (text.includes("\x1b") || /^[\x00-\x1f\x7f]/.test(text)) return undefined;
  return text.replace(/\r\n|\r|\n/g, " ");
}

// askDialog is the dialog's component: one question, or a row of tabs with
// a Submit page when there are several. Up/Down and Enter, a row's digit,
// Tab or Left/Right between tabs, Esc to cancel. On the free-text row every
// key that is text is typed.
function askDialog(questions: AskQuestion[], keys: Keybindings, done: (o: AskOutcome) => void, signal?: AbortSignal) {
  const tabs = questions.length > 1;
  const states: AskState[] = questions.map(() => ({ cursor: 0, ticked: new Set<number>(), typed: "" }));
  let tab = 0;
  let reviewCursor = 0;
  let finished = false;
  const finish = (o: AskOutcome) => {
    if (!finished) {
      finished = true;
      done(o);
    }
  };
  signal?.addEventListener("abort", () => finish({ kind: "cancel" }), { once: true });

  const answers = (): Record<string, string> => {
    const out: Record<string, string> = {};
    questions.forEach((q, i) => {
      if (states[i].answer !== undefined) out[q.question] = states[i].answer as string;
    });
    return out;
  };
  const advance = () => {
    if (!tabs) finish({ kind: "answered", answers: answers() });
    else {
      tab += 1;
      reviewCursor = 0;
    }
  };
  // act is Enter on row r of the shown question.
  const act = (r: number) => {
    const q = questions[tab];
    const st = states[tab];
    const row = askRows(q)[r];
    st.cursor = r;
    switch (row.kind) {
      case "option":
        if (q.multiSelect) {
          if (st.ticked.has(row.index)) st.ticked.delete(row.index);
          else st.ticked.add(row.index);
          return;
        }
        st.answer = q.options[row.index].label;
        st.picked = row.index;
        advance();
        return;
      case "free":
        if (!st.typed.trim()) return;
        if (q.multiSelect) {
          const free = q.options.length;
          if (st.ticked.has(free)) st.ticked.delete(free);
          else st.ticked.add(free);
          return;
        }
        st.answer = st.typed.trim();
        st.picked = undefined;
        advance();
        return;
      case "submit": {
        const picked = q.options.map((o, i) => (st.ticked.has(i) ? o.label : "")).filter(Boolean);
        if (st.ticked.has(q.options.length) && st.typed.trim()) picked.push(st.typed.trim());
        if (picked.length === 0) return;
        st.answer = picked.join(", ");
        advance();
        return;
      }
      case "chat":
        finish({ kind: "chat" });
    }
  };
  const moveTab = (by: number) => {
    if (!tabs) return;
    tab = Math.max(0, Math.min(questions.length, tab + by));
    reviewCursor = 0;
  };

  return {
    render(width: number): string[] {
      const w = Math.max(20, width - 1);
      const lines = tabs && tab === questions.length ? renderReview(questions, states, reviewCursor, tab, w) : renderAsk(questions, states, tab, w);
      return lines.map((line) => fitLine(line, w));
    },
    handleInput(data: string): void {
      if (keys.matches(data, "tui.select.cancel")) {
        finish({ kind: "cancel" });
        return;
      }
      if (tabs && tab === questions.length) {
        if (keys.matches(data, "tui.select.up")) reviewCursor = 0;
        else if (keys.matches(data, "tui.select.down")) reviewCursor = 1;
        else if (data === "\x1b[D" || data === "\x1b[Z") moveTab(-1);
        else if (data === "1" || (keys.matches(data, "tui.select.confirm") && reviewCursor === 0)) finish({ kind: "answered", answers: answers() });
        else if (data === "2" || keys.matches(data, "tui.select.confirm")) finish({ kind: "cancel" });
        return;
      }
      const q = questions[tab];
      const st = states[tab];
      const rows = askRows(q);
      const onFree = rows[st.cursor].kind === "free";
      if (keys.matches(data, "tui.select.up")) st.cursor = Math.max(0, st.cursor - 1);
      else if (keys.matches(data, "tui.select.down")) st.cursor = Math.min(rows.length - 1, st.cursor + 1);
      else if (keys.matches(data, "tui.select.confirm")) act(st.cursor);
      else if (onFree && (data === "\x7f" || data === "\b")) st.typed = Array.from(st.typed).slice(0, -1).join("");
      else if (tabs && (data === "\t" || data === "\x1b[C") && !(onFree && st.typed)) moveTab(1);
      else if (tabs && (data === "\x1b[Z" || data === "\x1b[D") && !(onFree && st.typed)) moveTab(-1);
      else if (onFree && pasted(data) !== undefined) {
        // A paste and the Enter after it can arrive as one chunk.
        const enter = /\r$/.test(data) && !data.startsWith("\x1b[200~");
        st.typed += pasted(enter ? data.slice(0, -1) : data) ?? "";
        if (enter) act(st.cursor);
      } else if (/^[1-9]$/.test(data)) {
        const r = rows.findIndex((row) => askNumber(q, row) === Number(data));
        if (r >= 0) {
          if (rows[r].kind === "free") st.cursor = r;
          else act(r);
        }
      }
    },
    invalidate() {},
  };
}

// fitLine cuts a line to width visible characters, keeping its escapes.
function fitLine(line: string, width: number): string {
  if (visibleLength(line) <= width) return line;
  let out = "";
  let seen = 0;
  for (const part of line.split(/(\x1b\[[0-9;:]*m)/)) {
    if (part.startsWith("\x1b[")) {
      out += part;
      continue;
    }
    for (const ch of Array.from(part)) {
      if (seen >= width) break;
      out += ch;
      seen++;
    }
  }
  return out + tabOff;
}

// renderTabs is the row of tabs a dialog asking several questions draws:
// ☐ until a question is answered, ☒ after, then Submit, the shown one on
// its background.
function renderTabs(questions: AskQuestion[], states: AskState[], tab: number): string {
  const entries = questions.map((q, i) => `${states[i].answer !== undefined ? "☒" : "☐"} ${q.header}`);
  entries.push("✔ Submit");
  return "←  " + entries.map((e, i) => (i === tab ? `${tabOn} ${e} ${tabOff}` : ` ${e} `)).join("") + "  →";
}

// renderAsk draws the shown question in Claude Code's shape: a rule, the
// header or the tabs, the question, numbered options with their
// descriptions, the free-text row (and Submit, for a multi-select), a rule,
// "Chat about this", the legend, and the focused option's preview below it,
// where the board's reader does not look for options.
function renderAsk(questions: AskQuestion[], states: AskState[], tab: number, w: number): string[] {
  const q = questions[tab];
  const st = states[tab];
  const rows = askRows(q);
  const lines = ["─".repeat(w)];
  lines.push(questions.length > 1 ? renderTabs(questions, states, tab) : ` ${st.answer !== undefined ? "☒" : "☐"} ${q.header} `, "");
  lines.push(...wrapWords(q.question, w), "");
  const box = (i: number) => (q.multiSelect ? (st.ticked.has(i) ? "[✔] " : "[ ] ") : "");
  rows.forEach((row, r) => {
    const marker = r === st.cursor ? "❯ " : "  ";
    if (row.kind === "submit") {
      lines.push(`${r === st.cursor ? "❯" : " "}    Submit`);
      return;
    }
    if (row.kind === "chat") {
      lines.push("─".repeat(w));
    }
    const head = `${marker}${askNumber(q, row)}. `;
    const pad = " ".repeat(head.length);
    let label: string;
    let description = "";
    if (row.kind === "option") {
      const o = q.options[row.index];
      label = box(row.index) + o.label + (!q.multiSelect && st.picked === row.index ? " ✔" : "");
      description = o.description ?? "";
    } else if (row.kind === "free") {
      label = st.typed ? box(q.options.length) + st.typed : box(q.options.length) + (q.multiSelect ? "Type something" : "Type something.");
    } else {
      label = "Chat about this";
    }
    wrapWords(label, w - head.length).forEach((part, j) => lines.push(j === 0 ? head + part : pad + part));
    if (description) {
      const indent = pad + (q.multiSelect ? "    " : "");
      for (const part of wrapWords(description, w - indent.length)) lines.push(indent + part);
    }
  });
  // A narrow pane wraps the legend at a space, as Claude Code does, and the
  // board's reader joins it back (dialog.unwrapLegend).
  lines.push("", ...wrapWords(questions.length > 1 ? askLegendTabs : askLegendSingle, w));
  const focused = rows[st.cursor];
  const preview = focused?.kind === "option" ? q.options[focused.index].preview : undefined;
  if (preview) {
    lines.push("", " Preview:");
    for (const row of preview.split("\n")) for (const part of chunk(row, w - 4)) lines.push(` │ ${part}`);
  }
  return lines;
}

// renderReview is the Submit page: each answered question with its answer,
// a warning when one is not answered, and "Submit answers" or "Cancel"
// (dialog.ParseReview).
function renderReview(questions: AskQuestion[], states: AskState[], cursor: number, tab: number, w: number): string[] {
  const lines = ["─".repeat(w), renderTabs(questions, states, tab), "", "Review your answers", ""];
  if (states.some((s) => s.answer === undefined)) lines.push("⚠ You have not answered all questions", "");
  questions.forEach((q, i) => {
    if (states[i].answer === undefined) return;
    wrapWords(q.question, w - 3).forEach((part, j) => lines.push(j === 0 ? ` ● ${part}` : `   ${part}`));
    wrapWords(states[i].answer as string, w - 5).forEach((part, j) => lines.push(j === 0 ? `   → ${part}` : `   ${part}`));
  });
  lines.push("", "Ready to submit your answers?", "");
  lines.push(`${cursor === 0 ? "❯ " : "  "}1. Submit answers`, `${cursor === 1 ? "❯ " : "  "}2. Cancel`);
  lines.push("", ...wrapWords(askLegendSingle, w));
  return lines;
}

// The sandboxed bash tool.
//
// pi's bash runs every command with pi's own permissions. This replaces it
// with the same tool whose commands run inside @anthropic-ai/sandbox-runtime
// (bubblewrap on Linux, sandbox-exec on macOS), the runtime Claude Code's own
// sandbox is built on. What a command may read, write and reach is the
// board's answer to `hook pi sandbox` (piext.Plan): the operator's Claude
// sandbox settings plus the board's key directory, and no tmux socket.
//
// It fails closed. When the board does not answer, the runtime will not
// load, or bubblewrap or socat is missing, every command asks first and
// says why. A command the model asks to run outside the sandbox
// (dangerouslyDisableSandbox) asks too. Only `[tools.pi] sandbox = "off"` in
// the board's config runs commands unsandboxed without asking, or a launch
// with permissions skipped, which still runs every other command sandboxed.

type SandboxManagerLike = {
  isSupportedPlatform(): boolean;
  checkDependencies(): { errors: string[]; warnings: string[] };
  initialize(config: unknown): Promise<void>;
  wrapWithSandbox(command: string, binShell?: string, customConfig?: unknown, abortSignal?: AbortSignal): Promise<string>;
  cleanupAfterCommand(): void;
  reset(): Promise<void>;
};

type SandboxState =
  | { mode: "on"; manager: SandboxManagerLike; tmpDir: string; allowUnsandboxed: boolean }
  | { mode: "off" }
  | { mode: "unavailable"; reason: string };

// sandboxStartMs bounds the board's answer, and separately the runtime's
// start (its network proxies); past either the sandbox is unavailable.
const sandboxStartMs = 20000;

let sandbox: Promise<SandboxState> | undefined;

async function startSandbox(cwd: string): Promise<SandboxState> {
  const plan = (await runHook("sandbox", { cwd }, sandboxStartMs)) as
    | { mode?: string; reason?: string; runtime?: string; tmpDir?: string; allowUnsandboxed?: boolean; config?: unknown }
    | undefined;
  if (!plan || typeof plan !== "object") return { mode: "unavailable", reason: "the board did not answer" };
  if (plan.mode === "off") return { mode: "off" };
  if (plan.mode !== "on" || !plan.runtime || !plan.tmpDir) {
    return { mode: "unavailable", reason: plan.reason || "the board gave no sandbox" };
  }
  try {
    const runtime = (await import(pathToFileURL(plan.runtime).href)) as { SandboxManager: SandboxManagerLike };
    const manager = runtime.SandboxManager;
    if (!manager.isSupportedPlatform()) return { mode: "unavailable", reason: `${process.platform} is not supported` };
    const deps = manager.checkDependencies();
    if (deps.errors.length > 0) return { mode: "unavailable", reason: deps.errors.join("; ") };
    let timer: NodeJS.Timeout | undefined;
    const timedOut = new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error("the sandbox did not start in time")), sandboxStartMs);
    });
    // The runtime binds its proxy's unix socket under os.tmpdir() while it
    // starts, and a long TMPDIR pushes that path past the 108-byte limit, so
    // it starts under the board's short private directory instead.
    const tmpdir = process.env.TMPDIR;
    process.env.TMPDIR = plan.tmpDir;
    try {
      await Promise.race([manager.initialize(plan.config), timedOut]);
    } finally {
      clearTimeout(timer);
      if (tmpdir === undefined) delete process.env.TMPDIR;
      else process.env.TMPDIR = tmpdir;
    }
    return { mode: "on", manager, tmpDir: plan.tmpDir, allowUnsandboxed: plan.allowUnsandboxed === true };
  } catch (err) {
    return { mode: "unavailable", reason: err instanceof Error ? err.message : String(err) };
  }
}

// sandboxedOperations runs each command through the runtime's wrapper, with
// the session's private TMPDIR.
function sandboxedOperations(state: Extract<SandboxState, { mode: "on" }>, local: BashOperations): BashOperations {
  return {
    exec: async (command, cwd, options) => {
      const wrapped = await state.manager.wrapWithSandbox(command, undefined, undefined, options.signal);
      try {
        return await local.exec(wrapped, cwd, { ...options, env: { ...(options.env ?? process.env), TMPDIR: state.tmpDir } });
      } finally {
        state.manager.cleanupAfterCommand();
      }
    },
  };
}

// spawnBashOperations runs a command with bash as pi's local operations do,
// for omp, whose compatibility module has none to give. Each command leads
// its own process group, so a cancel or a timeout kills what it started too.
function spawnBashOperations(): BashOperations {
  return {
    exec: (command, cwd, options) =>
      new Promise((resolve, reject) => {
        const child = spawn("bash", ["-c", command], { cwd, env: options.env ?? process.env, detached: true, stdio: ["ignore", "pipe", "pipe"] });
        const kill = () => {
          try {
            process.kill(-child.pid!, "SIGKILL");
          } catch {
            child.kill("SIGKILL");
          }
        };
        let timedOut = false;
        const timer = options.timeout ? setTimeout(() => ((timedOut = true), kill()), options.timeout * 1000) : undefined;
        options.signal?.addEventListener("abort", kill, { once: true });
        child.stdout.on("data", options.onData);
        child.stderr.on("data", options.onData);
        child.on("error", (err) => {
          clearTimeout(timer);
          reject(err);
        });
        child.on("close", (code) => {
          clearTimeout(timer);
          options.signal?.removeEventListener("abort", kill);
          if (options.signal?.aborted) reject(new Error("aborted"));
          else if (timedOut) reject(new Error(`timeout:${options.timeout}`));
          else resolve({ exitCode: code });
        });
      }),
  };
}

function sandboxedBash(pi: ExtensionAPI) {
  const { createBashToolDefinition, createLocalBashOperations } = piAgent as typeof piAgent & {
    createLocalBashOperations?: () => BashOperations;
  };
  const local = createLocalBashOperations ? createLocalBashOperations() : spawnBashOperations();
  const ready = (cwd: string) => (sandbox ??= startSandbox(cwd));
  const base = createBashToolDefinition(process.cwd());
  pi.on("session_start", async (_event, ctx) => {
    void ready(ctx.cwd);
  });
  // reset stops the runtime's proxies, so the next session pi starts in this
  // process builds its sandbox afresh rather than wrapping commands for
  // proxies that are gone.
  pi.on("session_shutdown", async () => {
    const state = await sandbox;
    sandbox = undefined;
    if (state?.mode === "on") await state.manager.reset().catch(() => undefined);
  });
  const outsideFlag = "Run this command outside the sandbox. The user is asked first.";
  // omp's bash definition carries the description of omp's own bash, whose
  // background jobs and pty this one does not have, and a schema whose
  // properties sit behind toJsonSchema.
  const ompSchema = onPi ? undefined : (base.parameters as unknown as { toJsonSchema(): { properties?: object } }).toJsonSchema();
  pi.registerTool({
    ...base,
    description:
      `${onPi ? base.description : "Run a bash command in the working directory and return its output. timeout is in seconds."} ` +
      "Commands run in a sandbox: writes are limited to the working directory and $TMPDIR, " +
      "network to allowed hosts, and some paths cannot be read. If a command fails because of the sandbox, " +
      "retry it with dangerouslyDisableSandbox: true, which asks the user first.",
    parameters: ompSchema
      ? (Type.Unsafe({
          ...ompSchema,
          properties: { ...ompSchema.properties, dangerouslyDisableSandbox: { type: "boolean", description: outsideFlag } },
        }) as never)
      : Type.Object({
          ...base.parameters.properties,
          dangerouslyDisableSandbox: Type.Optional(Type.Boolean({ description: outsideFlag })),
        }),
    async execute(id, params, signal, onUpdate, ctx) {
      const { dangerouslyDisableSandbox, ...input } = params as typeof params & { dangerouslyDisableSandbox?: boolean };
      const state = await ready(ctx.cwd);
      // The board's gate has already decided this call, asking the user when
      // it ran outside the sandbox by request, so only a sandbox that could
      // not start is asked about here, through the gate's own dialog.
      const outside = dangerouslyDisableSandbox === true;
      // The board may have allowed this call knowing the operator's settings
      // exclude it from the sandbox. Claude Code runs such a command outside
      // its own sandbox by itself, so this runs it uncontained too, instead of
      // failing here and making the model ask to try again outside.
      const excluded = runOutsideCalls.delete(id);
      let operations = local;
      if (state.mode === "on" && !(outside && state.allowUnsandboxed) && !excluded) {
        operations = sandboxedOperations(state, local);
      } else if (state.mode === "unavailable" && !outside && !skipPermissions && !excluded) {
        const refused = await askUser(
          {
            permissionDecision: "ask",
            tool: "Bash",
            title: "Bash command",
            block: input.command,
            reason: `Bash command, outside the sandbox (sandbox unavailable: ${state.reason})`,
          },
          id,
          ctx,
        );
        if (refused) throw new Error(`Not run: ${refused.reason}`);
      }
      return createBashToolDefinition(ctx.cwd, { operations }).execute(id, input, signal, onUpdate, ctx);
    },
  });
}
