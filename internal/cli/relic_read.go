package cli

import (
	"context"
	"io"
	"strings"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
	"github.com/dgoings/workbook/internal/projection"
)

// openRelicReadService opens the repository for a command that only reads, so
// a checkout with no acting person can still read its relics. Its Reader is
// the local index, which brings itself up to the relic refs before it answers
// and reads from Git any relic it holds no usable row for. The release closes
// the index.
//
// Only reads go through the index. A command that changes a relic opens a
// task session and reads the relic from Git (see mutateRelic), so a write
// never folds onto a snapshot the index built.
func openRelicReadService(ctx context.Context, cwd string, stderr io.Writer) (core.RelicService, func(), error) {
	service, repository, err := openRelicServiceFor(ctx, cwd, stderr, false)
	if err != nil {
		return core.RelicService{}, nil, err
	}
	store, release, err := openProjection(ctx, repository, service.Config)
	if err != nil {
		return core.RelicService{}, nil, err
	}
	return relicReadServiceOver(service, store, repository), release, nil
}

// relicReadServiceOver is service reading through store's relic index, which
// answers from repository what it cannot answer itself. Each call takes a new
// index reader, which brings the index up to the relic refs once, so a caller
// that outlives one read, as workbook serve does, calls this for each.
func relicReadServiceOver(service core.RelicService, store *projection.Store, repository *gitstore.Repository) core.RelicService {
	index := store.RelicReader()
	service.Reader = index
	service.Links = index
	service.HistoryReader = index
	service.Tasks = indexedTaskReader{index: store, repository: repository}
	return service
}

// indexedTaskReader is the task reader a relic read marks removed link
// targets through: the index, or the repository when the index cannot be
// built or read, as the relic reads themselves fall back.
type indexedTaskReader struct {
	index      core.TaskReader
	repository core.TaskReader
}

func (r indexedTaskReader) List(ctx context.Context, config core.ProjectConfig) ([]core.Snapshot, error) {
	snapshots, err := r.index.List(ctx, config)
	if err != nil && ctx.Err() == nil {
		return r.repository.List(ctx, config)
	}
	return snapshots, err
}

func (r indexedTaskReader) Get(ctx context.Context, config core.ProjectConfig, taskID string) (core.Snapshot, error) {
	snapshot, err := r.index.Get(ctx, config, taskID)
	if err != nil && ctx.Err() == nil && core.CategoryOf(err) != core.CategoryNotFound {
		return r.repository.Get(ctx, config, taskID)
	}
	return snapshot, err
}

func (r indexedTaskReader) Resolve(ctx context.Context, config core.ProjectConfig, prefix string) (string, error) {
	taskID, err := r.index.Resolve(ctx, config, prefix)
	if err != nil && ctx.Err() == nil && core.CategoryOf(err) != core.CategoryNotFound && core.CategoryOf(err) != core.CategoryValidation {
		return r.repository.Resolve(ctx, config, prefix)
	}
	return taskID, err
}

// damagedTaskWarnings is one warning for each task the local index holds as
// damaged, for a read that answered from the index without it. It reports
// what the index recorded and lists no ref: a read that lists the tasks, such
// as list or next, has just recorded any damage, and one that named a task by
// its full ID deliberately read no other.
//
// A reader that is not the index, or an index that cannot be read, has
// nothing to add: such a read answered from Git, which reads every task it
// needs and refuses a damaged one.
func damagedTaskWarnings(ctx context.Context, reader core.TaskReader, config core.ProjectConfig) ([]core.Warning, error) {
	if indexed, ok := reader.(indexedTaskReader); ok {
		reader = indexed.index
	}
	store, ok := reader.(*projection.Store)
	if !ok {
		return nil, nil
	}
	damaged, err := store.RecordedDamagedTasks(ctx, config)
	if err != nil {
		return nil, ctx.Err()
	}
	warnings := make([]core.Warning, 0, len(damaged))
	for _, task := range damaged {
		warnings = append(warnings, projection.DamagedTaskWarning(task))
	}
	return warnings, nil
}

// refuseDamagedTasks refuses a command that needs every task, such as
// compact, when the local index holds one as damaged. Reads carry on without
// a damaged task and warn; a command that selects among every task, or
// rewrites history, must not act on a set with one missing.
func refuseDamagedTasks(ctx context.Context, store *projection.Store, config core.ProjectConfig, command string) error {
	damaged, err := store.DamagedTasks(ctx, config)
	if err != nil || len(damaged) == 0 {
		return err
	}
	task := damaged[0]
	return core.Errorf(core.CategoryCorruptData,
		"%s needs every task, and task %s is damaged (%s); run \"workbook validate\" to see what is wrong",
		command, task.TaskID, strings.Join(strings.Fields(task.Reason), " "))
}
