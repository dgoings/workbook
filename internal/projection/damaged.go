package projection

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/gitstore"
)

// DamagedTask is a task the cache holds no row for because its tip could not
// be read: the head its ref named when it was read, and why the read failed.
//
// Workbook writes no such task. One is made by rewriting a task's ref or its
// stored documents with Git or another tool. The cache holds every other task
// beside it, so reads answer and name it in a warning, and `workbook validate`
// is the command that fails on it.
type DamagedTask struct {
	TaskID string `json:"taskId"`
	Head   string `json:"head"`
	Reason string `json:"reason"`
}

// DamagedTasks brings the cache up to the task refs, as every read does, and
// returns the tasks it holds as damaged, in task ID order. A read that
// answered from the cache calls it to say what the answer left out.
func (s *Store) DamagedTasks(ctx context.Context, config core.ProjectConfig) ([]DamagedTask, error) {
	if err := s.validateConfig(config); err != nil {
		return nil, err
	}
	var damaged []DamagedTask
	err := s.withActiveDatabase(ctx, func(ctx context.Context) error {
		if _, err := s.refreshActive(ctx); err != nil {
			return err
		}
		var err error
		damaged, err = s.queryDamagedTasks(ctx)
		return err
	})
	return damaged, err
}

// RecordedDamagedTasks returns the tasks the cache holds as damaged, in task
// ID order, as the last read that listed the task refs left them. It reads no
// ref, so a read that named one task, which lists no other, can report what
// is known without the cost of listing them.
func (s *Store) RecordedDamagedTasks(ctx context.Context, config core.ProjectConfig) ([]DamagedTask, error) {
	if err := s.validateConfig(config); err != nil {
		return nil, err
	}
	var damaged []DamagedTask
	err := s.withActiveDatabase(ctx, func(ctx context.Context) error {
		var err error
		damaged, err = s.queryDamagedTasks(ctx)
		return err
	})
	return damaged, err
}

func (s *Store) queryDamagedTasks(ctx context.Context) ([]DamagedTask, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, head, reason FROM damaged_tasks ORDER BY task_id`)
	if err != nil {
		return nil, s.databaseError("query damaged tasks", err)
	}
	defer rows.Close()
	var damaged []DamagedTask
	for rows.Next() {
		var task DamagedTask
		if err := rows.Scan(&task.TaskID, &task.Head, &task.Reason); err != nil {
			return nil, s.databaseError("read damaged task", err)
		}
		damaged = append(damaged, task)
	}
	if err := rows.Err(); err != nil {
		return nil, s.databaseError("read damaged tasks", err)
	}
	return damaged, nil
}

// damagedTaskHeads returns the tasks the cache holds as damaged, by task ID.
func (s *Store) damagedTaskHeads(ctx context.Context) (map[string]DamagedTask, error) {
	damaged, err := s.queryDamagedTasks(ctx)
	if err != nil {
		return nil, err
	}
	heads := make(map[string]DamagedTask, len(damaged))
	for _, task := range damaged {
		heads[task.TaskID] = task
	}
	return heads, nil
}

// DamagedTaskWarning is the warning a read gives for one task the cache holds
// as damaged. Its code is core.WarningDamagedTask.
func DamagedTaskWarning(task DamagedTask) core.Warning {
	return core.Warning{
		Code: core.WarningDamagedTask,
		Message: fmt.Sprintf("task %s is damaged (%s) and was left out; run \"workbook validate\" to see what is wrong",
			task.TaskID, singleLineReason(task.Reason)),
	}
}

// namedDamage is core.DamagedTaskRefusal for a failure to read one task's
// tip; any other failure, or none, is returned as it is.
func namedDamage(taskID string, err error) error {
	var damaged *core.DamagedTaskError
	if !errors.As(err, &damaged) {
		return err
	}
	return core.DamagedTaskRefusal(taskID, err.Error())
}

func singleLineReason(reason string) string {
	return strings.Join(strings.Fields(reason), " ")
}

// eachTipReader is a source that reads a batch of tips to the end, with
// each task's failure in place of its snapshot. The repository is one; a
// source that is not is read by readHealthyHeads' fallback.
type eachTipReader interface {
	ReadTaskHeadsEach(context.Context, core.ProjectConfig, []gitstore.TaskHead) ([]core.Snapshot, []error, error)
}

// readHealthyHeads reads the tips of heads, setting aside each task whose tip
// cannot be read as damaged rather than failing the whole read. The heads it
// returns are the ones it read, in order, each paired with its snapshot.
//
// A source that reads each tip to the end does it in one batch however many
// are damaged. Any other source is read whole and, when the read fails on one
// task, read again without it.
func (s *Store) readHealthyHeads(
	ctx context.Context,
	heads []gitstore.TaskHead,
) ([]gitstore.TaskHead, []core.Snapshot, []DamagedTask, error) {
	if len(heads) == 0 {
		return nil, nil, nil, nil
	}
	if each, ok := s.source.(eachTipReader); ok {
		snapshots, failures, err := each.ReadTaskHeadsEach(ctx, s.config, heads)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(snapshots) != len(heads) || len(failures) != len(heads) {
			return nil, nil, nil, core.Errorf(core.CategoryCorruptData,
				"task head batch returned %d snapshots, want %d", len(snapshots), len(heads))
		}
		var healthy []gitstore.TaskHead
		var read []core.Snapshot
		var damaged []DamagedTask
		for i, head := range heads {
			if failures[i] != nil {
				damaged = append(damaged, DamagedTask{TaskID: head.TaskID, Head: head.ObjectID, Reason: failures[i].Error()})
				continue
			}
			if err := validateReadSnapshot(head, snapshots[i]); err != nil {
				return nil, nil, nil, err
			}
			healthy = append(healthy, head)
			read = append(read, snapshots[i])
		}
		return healthy, read, damaged, nil
	}
	remaining := heads
	var damaged []DamagedTask
	for {
		if len(remaining) == 0 {
			return nil, nil, damaged, nil
		}
		snapshots, err := s.source.ReadTaskHeads(ctx, s.config, remaining)
		if err == nil {
			if len(snapshots) != len(remaining) {
				return nil, nil, nil, core.Errorf(core.CategoryCorruptData,
					"task head batch returned %d snapshots, want %d", len(snapshots), len(remaining))
			}
			for i, snapshot := range snapshots {
				if err := validateReadSnapshot(remaining[i], snapshot); err != nil {
					return nil, nil, nil, err
				}
			}
			return remaining, snapshots, damaged, nil
		}
		var task *core.DamagedTaskError
		if !errors.As(err, &task) {
			return nil, nil, nil, err
		}
		index := -1
		for i, head := range remaining {
			if head.TaskID == task.TaskID {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, nil, nil, err
		}
		damaged = append(damaged, DamagedTask{TaskID: task.TaskID, Head: remaining[index].ObjectID, Reason: err.Error()})
		remaining = append(append([]gitstore.TaskHead(nil), remaining[:index]...), remaining[index+1:]...)
	}
}

// recordDamage replaces whatever the cache holds for each damaged task with
// its damage record, and removes the records named in cleared.
func recordDamage(ctx context.Context, transaction *sql.Tx, damaged []DamagedTask, cleared []string) error {
	for _, task := range damaged {
		if err := deleteTask(ctx, transaction, task.TaskID); err != nil {
			return err
		}
		if err := deleteOperations(ctx, transaction, task.TaskID); err != nil {
			return err
		}
		if _, err := transaction.ExecContext(ctx,
			`INSERT OR REPLACE INTO damaged_tasks (task_id, head, reason) VALUES (?, ?, ?)`,
			task.TaskID, task.Head, task.Reason); err != nil {
			return cacheError("record damaged task", err)
		}
	}
	for _, taskID := range cleared {
		if err := clearDamage(ctx, transaction, taskID); err != nil {
			return err
		}
	}
	return nil
}

// clearDamage removes one task's damage record, as projecting the task does.
func clearDamage(ctx context.Context, transaction *sql.Tx, taskID string) error {
	if _, err := transaction.ExecContext(ctx, `DELETE FROM damaged_tasks WHERE task_id = ?`, taskID); err != nil {
		return cacheError("clear damaged task", err)
	}
	return nil
}

// damagedMatching returns the damaged tasks whose IDs start with prefix,
// case-insensitively, in task ID order.
func (s *Store) damagedMatching(ctx context.Context, prefix string) ([]DamagedTask, error) {
	damaged, err := s.queryDamagedTasks(ctx)
	if err != nil {
		return nil, err
	}
	needle := strings.ToLower(prefix)
	var matching []DamagedTask
	for _, task := range damaged {
		if strings.HasPrefix(strings.ToLower(task.TaskID), needle) {
			matching = append(matching, task)
		}
	}
	sort.Slice(matching, func(i, j int) bool { return matching[i].TaskID < matching[j].TaskID })
	return matching, nil
}

// resolveFullID answers Resolve for a full task ID, in any case, from that
// task's ref alone. It reports found false for anything that is not a full ID
// of this project's, or whose ref is not there, which Resolve then looks up
// as a prefix.
func (s *Store) resolveFullID(ctx context.Context, typed string) (string, bool, error) {
	taskID := strings.ToUpper(typed)
	if core.ValidateTaskIDShape(taskID) != nil {
		return "", false, nil
	}
	_, found, err := s.source.InspectTaskHead(ctx, s.config, taskID)
	if err != nil {
		if core.CategoryOf(err) == core.CategoryValidation {
			return "", false, nil
		}
		return "", false, err
	}
	return taskID, found, nil
}
