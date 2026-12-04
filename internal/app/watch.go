package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NelsonBrandao/work-ledger/internal/ledger"
	"github.com/NelsonBrandao/work-ledger/internal/task"
)

const defaultWatchInterval = 2 * time.Second

type watchOptions struct {
	list     listOptions
	cursor   string
	once     bool
	interval time.Duration
	timeout  time.Duration
}

// watchClock lets tests drive the poll loop without sleeping.
type watchClock struct {
	now  func() time.Time
	wait func(ctx context.Context, duration time.Duration) error
}

var realWatchClock = watchClock{
	now: time.Now,
	wait: func(ctx context.Context, duration time.Duration) error {
		timer := time.NewTimer(duration)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	},
}

func runWatch(paths ledger.Paths, arguments []string, asJSON bool, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return watchTasks(ctx, paths, arguments, asJSON, stdout, stderr, realWatchClock)
}

// watchTasks polls the active tasks and writes each one that enters the
// filtered set. A batch is written and flushed before the cursor is saved, so
// a crash between the two repeats that batch rather than losing it.
func watchTasks(ctx context.Context, paths ledger.Paths, arguments []string, asJSON bool, stdout, stderr io.Writer, clock watchClock) int {
	options, err := parseWatchArguments(arguments)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	config, err := ledger.Load(paths)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	filter, err := resolveListFilter(options.list, config)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	seen := map[string]bool{}
	if options.cursor != "" {
		if seen, err = ledger.LoadCursor(paths, options.cursor); err != nil {
			return writeError(stderr, asJSON, err)
		}
	}

	var deadline time.Time
	if options.timeout > 0 {
		deadline = clock.now().Add(options.timeout)
	}
	output := bufio.NewWriter(stdout)
	lastWarning := ""
	for first := true; ; first = false {
		filter.Now = clock.now()
		tasks, err := task.LoadAll(paths.Tasks)
		switch {
		case err != nil && first:
			return writeError(stderr, asJSON, err)
		case err != nil:
			// A task file can vanish or be half-edited between listing and
			// reading; the next poll usually sees a consistent ledger.
			if err.Error() != lastWarning {
				writeWarning(stderr, asJSON, fmt.Errorf("%w; retrying", err))
				lastWarning = err.Error()
			}
		default:
			lastWarning = ""
			current := map[string]bool{}
			var entered []task.Summary
			for _, matched := range task.FilterTasks(tasks, filter) {
				current[matched.ID] = true
				if !seen[matched.ID] {
					entered = append(entered, matched.Summary())
				}
			}
			if len(entered) > 0 {
				if err := writeWatchBatch(output, asJSON, entered); err != nil {
					return writeError(stderr, asJSON, fmt.Errorf("write watch output: %w", err))
				}
			}
			changed := len(entered) > 0 || len(current) != len(seen)
			seen = current
			if changed && options.cursor != "" {
				if err := ledger.SaveCursor(paths, options.cursor, seen); err != nil {
					return writeError(stderr, asJSON, err)
				}
			}
			if len(entered) > 0 && options.once {
				return 0
			}
		}

		wait := options.interval
		if !deadline.IsZero() {
			remaining := deadline.Sub(clock.now())
			if remaining <= 0 {
				return 0
			}
			wait = min(wait, remaining)
		}
		if err := clock.wait(ctx, wait); err != nil {
			return 0
		}
	}
}

func writeWatchBatch(output *bufio.Writer, asJSON bool, summaries []task.Summary) error {
	if asJSON {
		encoder := json.NewEncoder(output)
		for _, summary := range summaries {
			if err := encoder.Encode(summary); err != nil {
				return err
			}
		}
	} else {
		writeTaskRows(output, summaries)
	}
	return output.Flush()
}

func writeWarning(stderr io.Writer, asJSON bool, err error) {
	if asJSON {
		_ = json.NewEncoder(stderr).Encode(map[string]string{"warning": err.Error()})
		return
	}
	fmt.Fprintf(stderr, "work-ledger: %v\n", err)
}

func parseWatchArguments(arguments []string) (watchOptions, error) {
	options := watchOptions{interval: defaultWatchInterval}
	var listArguments []string
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch argument {
		case "--once":
			options.once = true
		case "--cursor", "--interval", "--timeout":
			if index+1 >= len(arguments) {
				return options, fmt.Errorf("%s requires a value", argument)
			}
			index++
			value := arguments[index]
			switch argument {
			case "--cursor":
				if err := ledger.ValidateCursorName(value); err != nil {
					return options, err
				}
				options.cursor = value
			case "--interval":
				interval, err := time.ParseDuration(value)
				if err != nil || interval <= 0 {
					return options, fmt.Errorf("--interval must be a positive Go duration such as 500ms or 2s, got %q", value)
				}
				options.interval = interval
			case "--timeout":
				timeout, err := time.ParseDuration(value)
				if err != nil || timeout < 0 {
					return options, fmt.Errorf("--timeout must be a Go duration such as 30s or 10m, got %q", value)
				}
				options.timeout = timeout
			}
		case "--repo", "--parent", "--status", "--tag":
			listArguments = append(listArguments, argument)
			if index+1 < len(arguments) {
				index++
				listArguments = append(listArguments, arguments[index])
			}
		default:
			listArguments = append(listArguments, argument)
		}
	}
	list, err := parseListArguments("watch", listArguments)
	if err != nil {
		return options, err
	}
	options.list = list
	return options, nil
}
