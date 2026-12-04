package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/NelsonBrandao/work-ledger/internal/ledger"
	"github.com/NelsonBrandao/work-ledger/internal/task"
)

// scriptedClock runs one step per poll interval instead of sleeping, then
// stops the watch when the steps run out unless endless is set.
type scriptedClock struct {
	now     time.Time
	steps   []func()
	endless bool
	waits   []time.Duration
}

func (clock *scriptedClock) watchClock() watchClock {
	return watchClock{
		now: func() time.Time { return clock.now },
		wait: func(ctx context.Context, duration time.Duration) error {
			clock.waits = append(clock.waits, duration)
			clock.now = clock.now.Add(duration)
			if len(clock.steps) == 0 {
				if clock.endless {
					return nil
				}
				return context.Canceled
			}
			step := clock.steps[0]
			clock.steps = clock.steps[1:]
			step()
			return nil
		},
	}
}

func runScriptedWatch(t *testing.T, home string, clock *scriptedClock, arguments ...string) (int, string, string) {
	t.Helper()
	asJSON := false
	var commandArguments []string
	for _, argument := range arguments {
		if argument == "--json" {
			asJSON = true
			continue
		}
		commandArguments = append(commandArguments, argument)
	}
	var stdout, stderr bytes.Buffer
	exit := watchTasks(context.Background(), ledger.NewPaths(home), commandArguments, asJSON, &stdout, &stderr, clock.watchClock())
	return exit, stdout.String(), stderr.String()
}

func newWatchLedger(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "ledger")
	runCommand(t, nil, "--home", home, "init")
	return home
}

func emittedIDs(t *testing.T, output string) []string {
	t.Helper()
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		var summary task.Summary
		if err := json.Unmarshal([]byte(line), &summary); err != nil {
			t.Fatalf("decode watch line %q: %v", line, err)
		}
		ids = append(ids, summary.ID)
	}
	return ids
}

func TestWatchEmitsTasksAsTheyEnterAndReenterTheFilter(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	runCommand(t, nil, "--home", home, "new", "First job", "--tag", "x")
	runCommand(t, nil, "--home", home, "new", "Untagged job")
	clock := &scriptedClock{now: time.Now(), steps: []func(){
		func() { runCommand(t, nil, "--home", home, "new", "Second job", "--tag", "x") },
		func() {},
		func() { runCommand(t, nil, "--home", home, "claim", "first-job", "--agent", "worker") },
		func() { runCommand(t, nil, "--home", home, "release", "first-job", "--agent", "worker") },
		func() { runCommand(t, nil, "--home", home, "update", "second-job", "--tag", "y") },
	}}

	exit, stdout, stderr := runScriptedWatch(t, home, clock, "--json", "--tag", "x", "--ready")
	if exit != 0 {
		t.Fatalf("watch exit = %d, stderr = %s", exit, stderr)
	}
	want := []string{"first-job", "second-job", "first-job"}
	if got := emittedIDs(t, stdout); !reflect.DeepEqual(got, want) {
		t.Fatalf("emitted %v, want %v", got, want)
	}
}

func TestWatchJSONLineMatchesListElement(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	runCommand(t, nil, "--home", home, "new", "Shaped job", "--tag", "x", "--repo", "github.com/acme/web", "--external-id", "sentry:9")

	exit, stdout, stderr := runScriptedWatch(t, home, &scriptedClock{now: time.Now()}, "--json", "--all")
	if exit != 0 {
		t.Fatalf("watch exit = %d, stderr = %s", exit, stderr)
	}
	if strings.Count(stdout, "\n") != 1 {
		t.Fatalf("watch output is not one line: %q", stdout)
	}
	var watched map[string]any
	if err := json.Unmarshal([]byte(stdout), &watched); err != nil {
		t.Fatal(err)
	}
	var listed []map[string]any
	if err := json.Unmarshal(runCommand(t, nil, "--home", home, "--json", "list"), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || !reflect.DeepEqual(watched, listed[0]) {
		t.Fatalf("watch line = %v, list element = %v", watched, listed)
	}
	if !reflect.DeepEqual(watched["legacy_ids"], []any{"sentry:9"}) {
		t.Fatalf("legacy_ids = %v", watched["legacy_ids"])
	}
}

func TestWatchHumanOutputUsesListRows(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	runCommand(t, nil, "--home", home, "new", "Readable job", "--priority", "high")

	exit, stdout, stderr := runScriptedWatch(t, home, &scriptedClock{now: time.Now()})
	if exit != 0 {
		t.Fatalf("watch exit = %d, stderr = %s", exit, stderr)
	}
	if want := "readable-job  todo      high     Readable job\n"; stdout != want {
		t.Fatalf("watch output = %q, want %q", stdout, want)
	}
}

func TestWatchCursorPersistsAcrossRuns(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	paths := ledger.NewPaths(home)
	runCommand(t, nil, "--home", home, "new", "Old job", "--tag", "x")

	watch := func() []string {
		t.Helper()
		exit, stdout, stderr := runScriptedWatch(t, home, &scriptedClock{now: time.Now()}, "--json", "--tag", "x", "--ready", "--cursor", "factory:main")
		if exit != 0 {
			t.Fatalf("watch exit = %d, stderr = %s", exit, stderr)
		}
		return emittedIDs(t, stdout)
	}

	if got := watch(); !reflect.DeepEqual(got, []string{"old-job"}) {
		t.Fatalf("first run emitted %v", got)
	}
	info, err := os.Stat(paths.CursorPath("factory:main"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cursor mode = %v, want 0600", info.Mode().Perm())
	}

	runCommand(t, nil, "--home", home, "new", "New job", "--tag", "x")
	if got := watch(); !reflect.DeepEqual(got, []string{"new-job"}) {
		t.Fatalf("second run emitted %v, want only new-job", got)
	}
	if got := watch(); len(got) != 0 {
		t.Fatalf("third run emitted %v, want nothing", got)
	}

	runCommand(t, nil, "--home", home, "claim", "old-job", "--agent", "worker")
	if got := watch(); len(got) != 0 {
		t.Fatalf("run after claim emitted %v, want nothing", got)
	}
	seen, err := ledger.LoadCursor(paths, "factory:main")
	if err != nil {
		t.Fatal(err)
	}
	if seen["old-job"] || !seen["new-job"] {
		t.Fatalf("cursor after claim = %v, want only new-job", seen)
	}
	runCommand(t, nil, "--home", home, "release", "old-job", "--agent", "worker")
	if got := watch(); !reflect.DeepEqual(got, []string{"old-job"}) {
		t.Fatalf("run after release emitted %v, want old-job again", got)
	}
}

func TestWatchOnceExitsAfterFirstBatch(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	clock := &scriptedClock{now: time.Now(), steps: []func(){
		func() {},
		func() {
			runCommand(t, nil, "--home", home, "new", "Alpha job", "--tag", "x")
			runCommand(t, nil, "--home", home, "new", "Beta job", "--tag", "x")
		},
		func() { runCommand(t, nil, "--home", home, "new", "Gamma job", "--tag", "x") },
	}}

	exit, stdout, stderr := runScriptedWatch(t, home, clock, "--json", "--tag", "x", "--once")
	if exit != 0 {
		t.Fatalf("watch exit = %d, stderr = %s", exit, stderr)
	}
	if got, want := emittedIDs(t, stdout), []string{"alpha-job", "beta-job"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("emitted %v, want %v", got, want)
	}
	if len(clock.steps) != 1 {
		t.Fatalf("watch kept polling after its first batch: %d steps left", len(clock.steps))
	}
}

func TestWatchTimeoutExitsQuietly(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	clock := &scriptedClock{now: time.Now(), endless: true}

	exit, stdout, stderr := runScriptedWatch(t, home, clock, "--json", "--once", "--interval", "2s", "--timeout", "5s")
	if exit != 0 || stdout != "" || stderr != "" {
		t.Fatalf("watch exit = %d, stdout = %q, stderr = %q", exit, stdout, stderr)
	}
	if want := []time.Duration{2 * time.Second, 2 * time.Second, time.Second}; !reflect.DeepEqual(clock.waits, want) {
		t.Fatalf("waits = %v, want %v", clock.waits, want)
	}
}

func TestWatchRetriesTransientReadErrors(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	broken := filepath.Join(ledger.NewPaths(home).Tasks, "half-written.md")
	clock := &scriptedClock{now: time.Now(), steps: []func(){
		func() {
			if err := os.WriteFile(broken, []byte("not a task"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		func() {},
		func() {
			if err := os.Remove(broken); err != nil {
				t.Fatal(err)
			}
			runCommand(t, nil, "--home", home, "new", "Recovered job")
		},
	}}

	exit, stdout, stderr := runScriptedWatch(t, home, clock, "--json")
	if exit != 0 {
		t.Fatalf("watch exit = %d, stderr = %s", exit, stderr)
	}
	if got := emittedIDs(t, stdout); !reflect.DeepEqual(got, []string{"recovered-job"}) {
		t.Fatalf("emitted %v", got)
	}
	if strings.Count(stderr, `"warning"`) != 1 || !strings.Contains(stderr, "retrying") {
		t.Fatalf("stderr = %q, want one retry warning", stderr)
	}
}

func TestWatchRejectsBadInput(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	for _, test := range []struct {
		arguments []string
		message   string
	}{
		{[]string{"--cursor", "../escape"}, "cursor name"},
		{[]string{"--cursor", "a/b"}, "cursor name"},
		{[]string{"--cursor", ""}, "cursor name"},
		{[]string{"--interval", "0s"}, "--interval"},
		{[]string{"--interval", "soon"}, "--interval"},
		{[]string{"--timeout", "-1s"}, "--timeout"},
		{[]string{"--bogus"}, "unknown watch option"},
		{[]string{"--all", "--repo", "github.com/acme/web"}, "--all cannot be combined"},
		{[]string{"--tag"}, "--tag requires a value"},
	} {
		exit, stdout, stderr := runScriptedWatch(t, home, &scriptedClock{now: time.Now()}, test.arguments...)
		if exit != 1 || stdout != "" || !strings.Contains(stderr, test.message) {
			t.Errorf("watch %v exit = %d, stdout = %q, stderr = %q; want an error containing %q", test.arguments, exit, stdout, stderr, test.message)
		}
	}

	broken := filepath.Join(ledger.NewPaths(home).Tasks, "broken.md")
	if err := os.WriteFile(broken, []byte("not a task"), 0o600); err != nil {
		t.Fatal(err)
	}
	if exit, _, stderr := runScriptedWatch(t, home, &scriptedClock{now: time.Now()}); exit != 1 || !strings.Contains(stderr, "broken.md") {
		t.Fatalf("watch on an unreadable ledger exit = %d, stderr = %q", exit, stderr)
	}

	missing := filepath.Join(t.TempDir(), "missing")
	if exit, _, _ := runScriptedWatch(t, missing, &scriptedClock{now: time.Now()}); exit != 1 {
		t.Fatalf("watch on a missing ledger exit = %d, want 1", exit)
	}
}

func TestWatchRunsWithTheRealClock(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	runCommand(t, nil, "--home", home, "new", "Real clock job")
	output := runCommand(t, nil, "--home", home, "--json", "watch", "--interval", "5ms", "--timeout", "30ms")
	if got := emittedIDs(t, string(output)); !reflect.DeepEqual(got, []string{"real-clock-job"}) {
		t.Fatalf("emitted %v", got)
	}
}

func TestNewExternalIDs(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	var created task.Summary
	output := runCommand(t, nil, "--home", home, "--json", "new", "Crash in checkout", "--external-id", "sentry:123", "--external-id", "linear:CON-7", "--external-id", "sentry:123")
	if err := json.Unmarshal(output, &created); err != nil {
		t.Fatal(err)
	}
	if want := []string{"sentry:123", "linear:CON-7"}; !reflect.DeepEqual(created.LegacyIDs, want) {
		t.Fatalf("legacy_ids = %v, want %v", created.LegacyIDs, want)
	}

	var shown task.Task
	if err := json.Unmarshal(runCommand(t, nil, "--home", home, "--json", "show", "sentry:123"), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.ID != created.ID {
		t.Fatalf("show sentry:123 = %s, want %s", shown.ID, created.ID)
	}
	if human := runCommand(t, nil, "--home", home, "show", "linear:CON-7", "--color", "never"); !bytes.Contains(human, []byte("Legacy IDs: sentry:123, linear:CON-7")) {
		t.Fatalf("show output = %s", human)
	}

	var child task.Summary
	if err := json.Unmarshal(runCommand(t, nil, "--home", home, "--json", "split", "sentry:123", "Fix the null cart", "--external-id", "sentry:456"), &child); err != nil {
		t.Fatal(err)
	}
	if child.Parent != created.ID || !reflect.DeepEqual(child.LegacyIDs, []string{"sentry:456"}) {
		t.Fatalf("split child = %#v", child)
	}

	var listed []task.Summary
	if err := json.Unmarshal(runCommand(t, nil, "--home", home, "--json", "list"), &listed); err != nil {
		t.Fatal(err)
	}
	sort.Slice(listed, func(left, right int) bool { return listed[left].ID < listed[right].ID })
	if len(listed) != 2 || len(listed[0].LegacyIDs) != 2 {
		t.Fatalf("list = %#v", listed)
	}
	if bytes.Contains(runCommand(t, nil, "--home", home, "--json", "new", "Plain task"), []byte("legacy_ids")) {
		t.Fatal("legacy_ids is not omitted when empty")
	}
}

func TestNewRejectsTakenExternalIDs(t *testing.T) {
	t.Parallel()

	home := newWatchLedger(t)
	runCommand(t, nil, "--home", home, "new", "Crash in checkout", "--external-id", "sentry:123")
	runCommand(t, nil, "--home", home, "new", "Archived crash", "--external-id", "sentry:999")
	runCommand(t, nil, "--home", home, "close", "archived-crash")
	runCommand(t, nil, "--home", home, "archive", "--yes")

	for _, test := range []struct {
		command  []string
		existing string
	}{
		{[]string{"new", "Same crash", "--external-id", "sentry:123"}, "crash-in-checkout"},
		{[]string{"new", "Same crash", "--external-id", "linear:CON-1", "--external-id", "crash-in-checkout"}, "crash-in-checkout"},
		{[]string{"new", "Old crash again", "--external-id", "sentry:999"}, "archived-crash"},
		{[]string{"split", "crash-in-checkout", "Child", "--external-id", "sentry:123"}, "crash-in-checkout"},
	} {
		var stdout, stderr bytes.Buffer
		if exit := Run(append([]string{"--home", home, "--json"}, test.command...), &stdout, &stderr); exit != 1 {
			t.Fatalf("%v exit = %d, want 1", test.command, exit)
		}
		var result map[string]string
		if err := json.Unmarshal(stderr.Bytes(), &result); err != nil {
			t.Fatalf("decode %v error %q: %v", test.command, stderr.String(), err)
		}
		if result["existing_id"] != test.existing || !strings.Contains(result["error"], test.existing) {
			t.Fatalf("%v error = %v, want existing_id %s", test.command, result, test.existing)
		}

		stderr.Reset()
		if exit := Run(append([]string{"--home", home}, test.command...), &stdout, &stderr); exit != 1 || !strings.Contains(stderr.String(), "already belongs to task "+test.existing) {
			t.Fatalf("%v human error = %q", test.command, stderr.String())
		}
	}

	var listed []task.Summary
	if err := json.Unmarshal(runCommand(t, nil, "--home", home, "--json", "list"), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 {
		t.Fatalf("a rejected create left tasks behind: %#v", listed)
	}

	for _, value := range []string{"has space", "", "semi;colon"} {
		var stdout, stderr bytes.Buffer
		if exit := Run([]string{"--home", home, "new", "Bad", "--external-id", value}, &stdout, &stderr); exit != 1 || !strings.Contains(stderr.String(), "external ID") {
			t.Fatalf("--external-id %q exit = %d, stderr = %q", value, exit, stderr.String())
		}
	}
}
