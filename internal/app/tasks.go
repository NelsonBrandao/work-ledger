package app

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/NelsonBrandao/work-ledger/internal/ledger"
	"github.com/NelsonBrandao/work-ledger/internal/lock"
	"github.com/NelsonBrandao/work-ledger/internal/repository"
	"github.com/NelsonBrandao/work-ledger/internal/task"
)

type newOptions struct {
	repositories []string
	tags         []string
	blockedBy    []string
	kind         string
	priority     string
	parent       string
	description  string
	externalIDs  []string
}

type listOptions struct {
	repository string
	parent     string
	statuses   []string
	tags       []string
	here       bool
	ready      bool
	all        bool
}

type showOptions struct {
	taskID string
	color  colorMode
}

func runNew(paths ledger.Paths, arguments []string, stdin io.Reader, asJSON bool, stdout, stderr io.Writer) int {
	options, title, err := parseNewArguments(arguments, stdin)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	config, err := ledger.Load(paths)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}

	repositories, err := resolveRepositoryScopes(options.repositories, config)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	release, err := lockExternalIDs(paths, options.externalIDs)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	defer release()
	allTasks, err := task.LoadAll(paths.Tasks, paths.Archive)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	if err := checkExternalIDs(allTasks, options.externalIDs); err != nil {
		return writeError(stderr, asJSON, err)
	}
	if options.parent != "" {
		parent, err := task.Find(allTasks, options.parent)
		if err != nil {
			return writeError(stderr, asJSON, err)
		}
		options.parent = parent.ID
	}
	if options.blockedBy, err = findTaskIDs(allTasks, options.blockedBy); err != nil {
		return writeError(stderr, asJSON, err)
	}
	created, err := task.New(title, options.kind, options.priority, repositories, time.Now())
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	created.Parent = options.parent
	created.BlockedBy = options.blockedBy
	created.Tags = options.tags
	created.LegacyIDs = options.externalIDs
	created.Body = options.description
	created, err = task.Create(paths.Tasks, created, task.TakenIDs(allTasks))
	if err != nil {
		return writeError(stderr, asJSON, err)
	}

	return writeResult(stdout, asJSON, created.Summary(), func() {
		fmt.Fprintf(stdout, "Created %s: %s\n", created.ID, created.Title)
	})
}

func runShow(paths ledger.Paths, arguments []string, asJSON bool, terminal terminalCapabilities, stdout, stderr io.Writer) int {
	options, err := parseShowArguments(arguments)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	if _, err := ledger.Load(paths); err != nil {
		return writeError(stderr, asJSON, err)
	}
	tasks, err := task.LoadAll(paths.Tasks, paths.Archive)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	selected, err := task.Find(tasks, options.taskID)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	body := selected.Body
	if !asJSON {
		body, err = renderTaskMarkdown(selected.Body, options.color, terminal)
		if err != nil {
			return writeError(stderr, asJSON, fmt.Errorf("render task Markdown: %w", err))
		}
	}
	return writeResult(stdout, asJSON, selected, func() {
		writeTaskShow(stdout, selected, body)
	})
}

func writeTaskShow(stdout io.Writer, selected task.Task, body string) {
	fmt.Fprintf(stdout, "%s (%s, %s)\n", selected.Title, selected.Status, selected.ID)
	fmt.Fprintf(stdout, "Kind: %s\n", selected.Kind)
	fmt.Fprintf(stdout, "Priority: %s\n", selected.Priority)
	fmt.Fprintf(stdout, "Repositories: %s\n", formatRepositoryScopes(selected.Repositories))
	if len(selected.Tags) > 0 {
		fmt.Fprintf(stdout, "Tags: %s\n", strings.Join(selected.Tags, ", "))
	}
	if len(selected.LegacyIDs) > 0 {
		fmt.Fprintf(stdout, "Legacy IDs: %s\n", strings.Join(selected.LegacyIDs, ", "))
	}
	if selected.Parent != "" {
		fmt.Fprintf(stdout, "Parent: %s\n", selected.Parent)
	}
	if len(selected.BlockedBy) > 0 {
		fmt.Fprintf(stdout, "Blocked by: %s\n", strings.Join(selected.BlockedBy, ", "))
	}
	if selected.Claim != nil {
		fmt.Fprintf(stdout, "Claim: %s (expires %s)\n", selected.Claim.Agent, selected.Claim.ExpiresAt)
	}
	fmt.Fprintf(stdout, "Created: %s\n", selected.CreatedAt)
	fmt.Fprintf(stdout, "Updated: %s\n\n", selected.UpdatedAt)
	fmt.Fprint(stdout, body)
}

func formatRepositoryScopes(scopes []task.RepositoryScope) string {
	if len(scopes) == 0 {
		return "none"
	}

	formatted := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if len(scope.Paths) == 0 {
			formatted = append(formatted, scope.ID)
			continue
		}
		formatted = append(formatted, fmt.Sprintf("%s (paths: %s)", scope.ID, strings.Join(scope.Paths, ", ")))
	}
	return strings.Join(formatted, "; ")
}

func parseShowArguments(arguments []string) (showOptions, error) {
	options := showOptions{color: colorModeAuto}
	var taskIDs []string
	for index := 0; index < len(arguments); index++ {
		switch arguments[index] {
		case "--color":
			if index+1 >= len(arguments) {
				return options, errors.New("--color requires auto, always, or never")
			}
			index++
			color, err := parseColorMode(arguments[index])
			if err != nil {
				return options, err
			}
			options.color = color
		default:
			if strings.HasPrefix(arguments[index], "-") {
				return options, fmt.Errorf("unknown show option %q", arguments[index])
			}
			taskIDs = append(taskIDs, arguments[index])
		}
	}
	if len(taskIDs) != 1 {
		return options, errors.New("usage: work-ledger show <task-id> [--color auto|always|never]")
	}
	options.taskID = taskIDs[0]
	return options, nil
}

func runList(paths ledger.Paths, arguments []string, asJSON bool, stdout, stderr io.Writer) int {
	options, err := parseListArguments("list", arguments)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	config, err := ledger.Load(paths)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	filter, err := resolveListFilter(options, config)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}

	tasks, err := task.LoadAll(paths.Tasks)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	matching := task.FilterTasks(tasks, filter)
	summaries := make([]task.Summary, 0, len(matching))
	for _, matchedTask := range matching {
		summaries = append(summaries, matchedTask.Summary())
	}

	return writeResult(stdout, asJSON, summaries, func() {
		writeTaskList(stdout, summaries)
	})
}

// resolveListFilter checks the scope options shared by list and watch and
// resolves the repository they name.
func resolveListFilter(options listOptions, config ledger.Config) (task.Filter, error) {
	if options.here && options.repository != "" {
		return task.Filter{}, errors.New("--here and --repo cannot be used together")
	}
	if options.all && (options.here || options.repository != "") {
		return task.Filter{}, errors.New("--all cannot be combined with --here or --repo")
	}
	repositoryID := ""
	if options.here {
		directory, err := os.Getwd()
		if err != nil {
			return task.Filter{}, fmt.Errorf("determine current directory: %w", err)
		}
		context, err := repository.Discover(directory)
		if err != nil {
			return task.Filter{}, err
		}
		repositoryID = repository.ResolveAlias(context.ID, config.RepositoryAliases)
	} else if options.repository != "" {
		scope, err := resolveRepositoryScope(options.repository, config)
		if err != nil {
			return task.Filter{}, err
		}
		repositoryID = scope.ID
	}
	return task.Filter{
		Repository: repositoryID,
		Parent:     options.parent,
		Statuses:   options.statuses,
		Tags:       options.tags,
		Ready:      options.ready,
	}, nil
}

func runSearch(paths ledger.Paths, arguments []string, asJSON bool, stdout, stderr io.Writer) int {
	if len(arguments) == 0 {
		return writeError(stderr, asJSON, errors.New("usage: work-ledger search <text>"))
	}
	if _, err := ledger.Load(paths); err != nil {
		return writeError(stderr, asJSON, err)
	}
	tasks, err := task.LoadAll(paths.Tasks)
	if err != nil {
		return writeError(stderr, asJSON, err)
	}
	matching := task.FilterTasks(tasks, task.Filter{Query: strings.Join(arguments, " ")})
	if len(matching) == 0 {
		var words []task.Task
		for _, word := range arguments {
			words = append(words, task.FilterTasks(tasks, task.Filter{Query: word})...)
		}
		matching = rankByMatches(words)
	}
	summaries := make([]task.Summary, 0, len(matching))
	for _, matchedTask := range matching {
		summaries = append(summaries, matchedTask.Summary())
	}
	return writeResult(stdout, asJSON, summaries, func() {
		writeTaskList(stdout, summaries)
	})
}

func parseNewArguments(arguments []string, stdin io.Reader) (newOptions, string, error) {
	var options newOptions
	var titles []string
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch argument {
		case "--repo", "--tag", "--blocked-by", "--kind", "--priority", "--parent", "--title", "--description", "--body", "--external-id":
			if index+1 >= len(arguments) {
				return options, "", fmt.Errorf("%s requires a value", argument)
			}
			index++
			value := arguments[index]
			switch argument {
			case "--repo":
				options.repositories = append(options.repositories, value)
			case "--tag":
				options.tags = append(options.tags, value)
			case "--blocked-by":
				options.blockedBy = append(options.blockedBy, value)
			case "--kind":
				options.kind = value
			case "--priority":
				options.priority = normalizePriority(value)
			case "--parent":
				options.parent = value
			case "--title":
				titles = append(titles, value)
			case "--description", "--body":
				options.description = value
			case "--external-id":
				if err := task.ValidateExternalID(value); err != nil {
					return options, "", err
				}
				if !slices.Contains(options.externalIDs, value) {
					options.externalIDs = append(options.externalIDs, value)
				}
			}
		default:
			if strings.HasPrefix(argument, "-") {
				return options, "", fmt.Errorf("unknown new option %q", argument)
			}
			titles = append(titles, argument)
		}
	}
	if len(titles) != 1 {
		return options, "", errors.New("usage: work-ledger new <title> [--description TEXT|-] [--repo <path-or-id>]...")
	}
	if options.description == "-" {
		contents, err := io.ReadAll(stdin)
		if err != nil {
			return options, "", fmt.Errorf("read description from stdin: %w", err)
		}
		options.description = string(contents)
	}
	return options, titles[0], nil
}

func parseListArguments(command string, arguments []string) (listOptions, error) {
	var options listOptions
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		switch argument {
		case "--all":
			options.all = true
		case "--here":
			options.here = true
		case "--ready":
			options.ready = true
		case "--repo", "--parent", "--status", "--tag":
			if index+1 >= len(arguments) {
				return options, fmt.Errorf("%s requires a value", argument)
			}
			index++
			value := arguments[index]
			switch argument {
			case "--repo":
				if options.repository != "" {
					return options, errors.New("--repo can only be specified once")
				}
				options.repository = value
			case "--parent":
				if options.parent != "" {
					return options, errors.New("--parent can only be specified once")
				}
				options.parent = value
			case "--status":
				options.statuses = append(options.statuses, value)
			case "--tag":
				options.tags = append(options.tags, value)
			}
		default:
			return options, fmt.Errorf("unknown %s option %q", command, argument)
		}
	}
	return options, nil
}

type externalIDTakenError struct {
	externalID string
	existingID string
}

func (err *externalIDTakenError) Error() string {
	return fmt.Sprintf("external ID %q already belongs to task %s", err.externalID, err.existingID)
}

// lockExternalIDs keeps two concurrent creates with the same external ID from
// both passing checkExternalIDs.
func lockExternalIDs(paths ledger.Paths, externalIDs []string) (func(), error) {
	var held []lock.Lock
	release := func() {
		for _, heldLock := range held {
			_ = heldLock.Release()
		}
	}
	for _, externalID := range externalIDs {
		heldLock, err := lock.Acquire(paths.Locks, "external-id:"+externalID, time.Now())
		if err != nil {
			release()
			return nil, fmt.Errorf("external ID %q: %w", externalID, err)
		}
		held = append(held, heldLock)
	}
	return release, nil
}

func checkExternalIDs(tasks []task.Task, externalIDs []string) error {
	for _, externalID := range externalIDs {
		if existing, found := task.FindExact(tasks, externalID); found {
			return &externalIDTakenError{externalID: externalID, existingID: existing.ID}
		}
	}
	return nil
}

func resolveRepositoryScopes(values []string, config ledger.Config) ([]task.RepositoryScope, error) {
	scopes := make([]task.RepositoryScope, 0, len(values))
	for _, value := range values {
		scope, err := resolveRepositoryScope(value, config)
		if err != nil {
			return nil, err
		}
		scopes = append(scopes, scope)
	}
	return scopes, nil
}

func resolveRepositoryScope(value string, config ledger.Config) (task.RepositoryScope, error) {
	if strings.TrimSpace(value) == "" {
		return task.RepositoryScope{}, errors.New("repository must not be empty")
	}
	if info, err := os.Stat(value); err == nil && info.IsDir() {
		context, err := repository.Discover(value)
		if err != nil {
			return task.RepositoryScope{}, err
		}
		return task.RepositoryScope{ID: repository.ResolveAlias(context.ID, config.RepositoryAliases)}, nil
	}
	if filepath.IsAbs(value) || strings.HasPrefix(value, ".") {
		return task.RepositoryScope{}, fmt.Errorf("repository path %q does not exist or is not a directory", value)
	}
	return task.RepositoryScope{ID: repository.ResolveAlias(value, config.RepositoryAliases)}, nil
}

func writeTaskList(stdout io.Writer, tasks []task.Summary) {
	if len(tasks) == 0 {
		fmt.Fprintln(stdout, "No tasks found.")
		return
	}
	writeTaskRows(stdout, tasks)
}

func writeTaskRows(stdout io.Writer, tasks []task.Summary) {
	width := 0
	for _, task := range tasks {
		width = max(width, len(task.ID))
	}
	for _, task := range tasks {
		status := task.Status
		if task.Stale {
			status = "stale"
		}
		fmt.Fprintf(stdout, "%-*s  %-9s %-8s %s\n", width, task.ID, status, task.Priority, task.Title)
	}
}

// rankByMatches orders tasks by how many of the per-word searches found them,
// so a search whose words never appear together still returns the closest
// tasks.
func rankByMatches(matches []task.Task) []task.Task {
	counts := make(map[string]int, len(matches))
	var unique []task.Task
	for _, match := range matches {
		if counts[match.ID] == 0 {
			unique = append(unique, match)
		}
		counts[match.ID]++
	}
	sort.SliceStable(unique, func(left, right int) bool {
		return counts[unique[left].ID] > counts[unique[right].ID]
	})
	return unique
}
