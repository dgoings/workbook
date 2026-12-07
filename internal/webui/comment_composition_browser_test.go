package webui

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
)

// A reader editing a comment with an input method — Japanese, Chinese, Korean
// and others compose a word before committing it — must not have that word
// committed early because the thread redrew under them. A redraw that took
// the open edit row out of the page and put it back blurred its box, and a
// blur ends a composition: the half-typed kana were committed, and the word
// the reader then chose landed after them. Driven in a real browser with the
// input method events Chrome itself raises, at a desktop and a phone size.

const (
	composeTaskID     = "WB-01J0000000000000000000CM00"
	composeOwnComment = "01J0000000000000000000CM01"
	composeArrival    = "01J0000000000000000000CM02"
)

// composeBoard serves one task whose thread holds a comment of the reader's
// own. A request to /test/arrive adds a comment from somebody else, which
// the board's next poll draws into the thread.
type composeBoard struct {
	mu      sync.Mutex
	arrived bool
}

func (board *composeBoard) task() core.Task {
	board.mu.Lock()
	defer board.mu.Unlock()
	stamp := time.Date(2026, time.November, 21, 9, 0, 0, 0, time.UTC)
	task := clientPlacementTask(composeTaskID, "Keep a composition intact", core.StatusInProgress, core.PriorityMedium)
	task.Head = "head-0"
	task.Comments = []core.Comment{{ID: composeOwnComment, Author: boardIdentity, Body: "Draft: ", CreatedAt: stamp}}
	if board.arrived {
		task.Head = "head-1"
		task.Comments = append(task.Comments, core.Comment{
			ID: composeArrival, Author: "kim@example.com", Body: "Looks right to me.", CreatedAt: stamp.Add(time.Minute),
		})
	}
	return task
}

func (board *composeBoard) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /test/arrive", func(response http.ResponseWriter, _ *http.Request) {
		board.mu.Lock()
		board.arrived = true
		board.mu.Unlock()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("/", NewHandler(Options{
		Identity: boardIdentity,
		List:     func(context.Context) ([]core.Task, error) { return []core.Task{board.task()}, nil },
		Update:   unexpectedTaskUpdate(t),
		// Never called: the reader does not save. It is configured because a
		// board without an edit route draws no Edit.
		EditComment: func(context.Context, string, core.CommentEditInput) (core.MutationResult, error) {
			t.Error("the test saved an edit")
			return core.MutationResult{}, core.Errorf(core.CategoryValidation, "not in this test")
		},
		History: func(_ context.Context, id string) (core.TaskDetail, error) {
			detail := historyDetail()
			detail.Task = board.task()
			return detail, nil
		},
	}))
	return mux
}

func TestBrowserKeepsACommentEditCompositionAcrossAThreadRedraw(t *testing.T) {
	t.Parallel()
	for _, size := range []struct {
		name          string
		width, height int
		phone         bool
	}{
		{name: "desktop", width: 1280, height: 900},
		{name: "phone", width: 390, height: 844, phone: true},
	} {
		t.Run(size.name, func(t *testing.T) {
			t.Parallel()
			board := &composeBoard{}
			var result struct {
				Value     string
				Ends      int
				Rows      int
				Focused   bool
				SameBox   bool
				Composing bool
			}
			openInBrowser(t, board.handler(t), browserPage{
				Width: size.width, Height: size.height, Phone: size.phone, Typing: !size.phone,
				Path: "/tasks/" + composeTaskID,
				Script: `
(async () => {
` + pageGeometryHelpers + `
  const rows = () => document.querySelectorAll('[data-task-panel="comments"] li.comment').length;
  const edit = () => [...document.querySelectorAll('[data-task-panel="comments"] button')].find((button) => button.textContent.trim() === "Edit");
  await waitFor(() => rows() === 1 && edit(), "the reader's own comment with its Edit");
  edit().click();
  const editor = () => document.querySelector("[data-comment-editor]");
  await waitFor(() => editor() && document.activeElement === editor(), "the edit box to take focus");
  const area = editor();
  area.setSelectionRange(area.value.length, area.value.length);
  let ends = 0;
  let composing = false;
  area.addEventListener("compositionstart", () => { composing = true; });
  area.addEventListener("compositionend", () => { composing = false; ends++; });
  // The kana for "nihon", half composed.
  await touchInput({ compose: "にほ" });
  if (!composing) throw new Error("the browser did not start a composition");
  await fetch("/test/arrive", { method: "POST" });
  await waitFor(() => rows() === 2, "the arriving comment to redraw the thread");
  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const stillComposing = composing;
  // The reader finishes the word and chooses it.
  await touchInput({ compose: "にほん" });
  await touchInput({ text: "日本" });
  return {
    value: area.value, ends, rows: rows(), focused: document.activeElement === area,
    sameBox: editor() === area, composing: stillComposing,
  };
})()`,
			}, &result)
			if result.Rows != 2 {
				t.Fatalf("the thread drew %d comments, want 2", result.Rows)
			}
			if !result.SameBox {
				t.Errorf("the redraw replaced the edit box")
			}
			if !result.Composing {
				t.Errorf("the redraw ended the composition")
			}
			if result.Value != "Draft: 日本" {
				t.Errorf("the edit box holds %q, want %q", result.Value, "Draft: 日本")
			}
			if result.Ends != 1 {
				t.Errorf("the composition ended %d times, want once, when the word was chosen", result.Ends)
			}
			if !result.Focused {
				t.Errorf("the edit box lost focus")
			}
		})
	}
}
