# CLI reference

All commands use this form:

```text
work-ledger [--home PATH] [--json] <command> [arguments]
```

`--home` selects a private ledger directory for this invocation. If it is not
given, Work Ledger uses `WORK_LEDGER_HOME`, then `~/.work-ledger`. `--json`
prints structured command results; errors are written to standard error and use
a non-zero exit status.

Use `work-ledger help <command>` or `work-ledger <command> --help` for a
complete description of that command's options and behavior. Both forms work
without an initialized ledger; `--json` returns the command, usage, purpose,
and detailed notes as structured data.

Every command that takes a task ID accepts the full ID, one of its `legacy_ids`, or any
unique prefix of the ID; an ambiguous prefix is rejected with the candidates.

Commands that change a task accept `--agent NAME`. When it is omitted, Work
Ledger uses `WORK_LEDGER_AGENT`, then the Claude Code (`CLAUDE_CODE_SESSION_ID`)
or Codex (`CODEX_SESSION_ID`) session, then `manual`. Mutation commands also
accept `--if-match ETAG`, which rejects the change if the task has changed
since a prior `show --json` call.

## Setup and diagnosis

```sh
work-ledger init
work-ledger doctor
work-ledger context
work-ledger prime
```

- `init` creates the ledger directory, configuration, task directories, and
  runtime-lock directory. It is safe to run again and never initializes Git.
- `doctor` validates the configuration, active tasks, archived tasks, IDs, and
  parent/blocker references.
- `context` shows the current Git checkout's normalized `origin` identifier
  and the ledger location. It can run before initialization and reports that
  state in its output.
- `prime` prints the short guide an agent reads at the start of a session:
  what belongs in the ledger, when to create a task, how to work one, the
  common commands, the ledger path, and the current repository identity when
  it can be discovered. Personal agent instructions only need to point at it.

## Creating and finding tasks

```sh
work-ledger new "Title" [--description TEXT|-] \
  [--kind task|bug|investigation|feature] \
  [--priority critical|high|normal|low] \
  [--repo PATH-OR-ID]... [--tag TAG]... \
  [--parent TASK-ID] [--blocked-by TASK-ID]... [--external-id ID]...

work-ledger show TASK-ID [--color auto|always|never]
work-ledger list [--all | --here | --repo PATH-OR-ID] \
  [--ready] [--status STATUS]... [--tag TAG]... [--parent TASK-ID]
work-ledger search TEXT...
```

`new` creates a `todo` task and prints its ID. The ID is the title as a slug of
up to six lowercase ASCII words, such as `fix-flaky-login-test`; when that ID is
already taken, active or archived, a random four-character suffix is added
(`fix-flaky-login-test-k3f9`). `--description` sets the task's Markdown
description, and `--description -` reads it from standard input. `create` and
`add` are aliases of `new`, `--title` is accepted in place of the positional
title, and `medium` is accepted as `normal`. Each `--repo`
can be either a Git checkout path or an already-normalized repository ID.
Repeated flags add multiple repositories, tags, and blockers. A task may have
no repositories when it is general planning work.

`--external-id` records an identifier from another system, such as
`sentry:123`, `linear:CON-42`, or `github.com/acme/web#17`, in the task's
`legacy_ids`, so every command accepts it in place of the task ID
(`work-ledger show sentry:123`). It is repeatable and also accepted by
`split`. A value is up to 200 characters of letters, digits, and
`. _ : / # @ + = -`. The create is rejected when any task, active or archived,
already has that value as its ID or one of its legacy IDs; the error names the
existing task, and with `--json` the error object on standard error also
carries it, so a program can update that task instead:

```json
{"error":"external ID \"sentry:123\" already belongs to task crash-in-checkout","existing_id":"crash-in-checkout"}
```

`show` renders a metadata header (including repositories, tags, relationships,
claim, and timestamps) before the full Markdown body. On an interactive
terminal, Markdown is rendered with headings, lists, links, tables, and
syntax-highlighted fenced code blocks. The default `--color auto` preserves
the raw Markdown body when output is piped; `--color always` forces ANSI output
and `--color never` renders without ANSI. `NO_COLOR` disables color in auto
mode. JSON output includes the original Markdown body and the current `etag`.
`list` searches active tasks only; `--all` is the explicit form for an
unscoped list, `--here` detects the current Git repository, and `--ready`
returns unblocked `todo` work plus stale tasks: tasks still `active` whose
claim expired because the session that held it stopped. JSON summaries include
`stale`, `claim`, `parent`, `legacy_ids`, and the task file's `path`. Multiple `--status` or `--tag` values are
an OR filter within that field. `search` matches titles, structured metadata,
and descriptions case-insensitively. When the words never appear together, it
returns the tasks that match any of them, those matching the most words first.

## Watching for new work

```sh
work-ledger watch [--all | --here | --repo PATH-OR-ID] \
  [--ready] [--status STATUS]... [--tag TAG]... [--parent TASK-ID] \
  [--cursor NAME] [--once] [--interval DURATION] [--timeout DURATION]
```

`watch` is for a long-running coordinator, such as an agent session that runs
`work-ledger --json watch --tag x --ready --cursor main --once` as a background
command and handles each batch when it exits. It takes the same filters as
`list`, polls the active tasks every `--interval` (a Go duration, default
`2s`), and prints each task that enters the filtered set. A task is printed
once while it stays in the set; when it leaves (claimed, closed, retagged) and
later comes back, for example when it is released to `todo`, it is printed
again.

Without `--cursor`, the tasks that already match are printed first. With
`--cursor NAME`, the tasks already printed are remembered in
`.runtime/cursors/NAME.json` under the ledger home, so a later run with the
same name prints only tasks that entered since. The cursor is saved after each
batch is written, so delivery is at least once. A name is up to 128 letters,
digits, `.`, `_`, `:`, or `-`.

`--once` exits 0 after the first non-empty batch. `--timeout` exits 0 once the
duration has passed, so with `--once` it prints nothing when no task arrived;
`0`, the default, waits forever. SIGINT and SIGTERM also exit 0. Bad filters
and a ledger that cannot be read at the first poll exit non-zero; a read error
on a later poll, such as a task file being replaced, is reported on standard
error and retried.

With `--json`, each task is one line holding the same object as an element of
`list --json`:

```json
{"id":"crash-in-checkout","title":"Crash in checkout","kind":"bug","status":"todo","priority":"normal","repositories":[],"tags":["x"],"updated_at":"2026-12-04T10:00:00Z","legacy_ids":["sentry:123"],"path":"/Users/me/.work-ledger/tasks/crash-in-checkout.md"}
```

Without `--json`, each task is one row in `list`'s format. Output is flushed
after every batch.

## Claims, descriptions, and updates

```sh
work-ledger claim TASK-ID [--agent NAME] [--lease DURATION] [--force] [--if-match ETAG]
work-ledger release TASK-ID [--agent NAME] [--force] [--if-match ETAG]
work-ledger edit TASK-ID [--append] [TEXT...] [--agent NAME] [--if-match ETAG]
work-ledger update TASK-ID [--agent NAME] [--if-match ETAG] \
  [--title TITLE] [--kind KIND] [--priority PRIORITY] [--status STATUS] \
  [--parent TASK-ID | --clear-parent] \
  [--repo PATH-OR-ID]... [--clear-repos] \
  [--tag TAG]... [--clear-tags] \
  [--blocked-by TASK-ID]... [--clear-blocked-by]
```

`claim` makes the task `active` and records a two-hour lease by default. Use a
Go duration such as `30m` or `4h` to change it. An unexpired claim held by
another agent is rejected unless `--force` is explicit; an expired one can be
taken over. `release` removes the claim and returns an active task to `todo`;
it releases another agent's unexpired claim only with `--force`.

A task's description is free-form Markdown below its title. `edit` replaces the
whole description with `TEXT`, keeping the title as its heading unless the text
starts with its own `# ` heading; `--append` adds `TEXT` as a new paragraph at
the end instead. Omit `TEXT` to read it from standard input. Agents are
expected to keep the description current, rewriting it as understanding
changes. `note` is an alias of `edit --append` kept for older instructions.

`update` changes only the metadata flags supplied. Supplying any `--repo`,
`--tag`, or `--blocked-by` flags replaces that whole list, so include the values
you want to keep. `--clear-*` explicitly empties the corresponding field.
Allowed statuses are `todo`, `active`, `blocked`, `done`, and `cancelled`;
common spellings such as `in-progress` and `closed` are accepted for them.

## Relationships and lifecycle

```sh
work-ledger split PARENT-ID "Child title" [new-task options]
work-ledger close TASK-ID ["Outcome"] [--agent NAME] [--force] [--if-match ETAG]
work-ledger archive --yes
work-ledger delete TASK-ID --yes
```

`split` creates a child task. It inherits the parent's repositories and tags
unless you provide replacements. `close` marks the task `done`, clears its
claim, and appends the optional outcome to the description as
`**Outcome:** ...`. It refuses to close a task another agent holds an
unexpired claim on unless `--force` is explicit.

`archive --yes` moves all `done` and `cancelled` tasks to `archive/<year>/`.
`delete --yes` permanently deletes an active task only when no task, including
an archived one, names it as a parent or blocker.
