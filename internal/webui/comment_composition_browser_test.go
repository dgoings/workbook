package webui

import (
	"context"
	"net/http"
	"strconv"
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

const composeTaskID = "WB-01J0000000000000000000CM00"

// composeComment is a comment in a composeBoard thread: one of the reader's
// own unless author says otherwise.
func composeComment(id, body string, minute int) core.Comment {
	return core.Comment{
		ID: "01J0000000000000000000CM" + id, Author: boardIdentity, Body: body,
		CreatedAt: time.Date(2026, time.November, 21, 9, minute, 0, 0, time.UTC),
	}
}

// composeBoard serves one task whose thread is before until a request to
// /test/arrive, and after from then on, which the board's next poll draws.
type composeBoard struct {
	mu            sync.Mutex
	before, after []core.Comment
	arrived       bool
}

func (board *composeBoard) task() core.Task {
	board.mu.Lock()
	defer board.mu.Unlock()
	task := clientPlacementTask(composeTaskID, "Keep a composition intact", core.StatusInProgress, core.PriorityMedium)
	task.Head = "head-0"
	task.Comments = board.before
	if board.arrived {
		task.Head = "head-1"
		task.Comments = board.after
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
	someoneElse := func(comment core.Comment) core.Comment {
		comment.Author = "kim@example.com"
		return comment
	}
	scenarios := []struct {
		name string
		// before and after are the thread before and after the change that
		// redraws it; open names the comments the reader has an Edit open on,
		// typing in the last.
		before, after []core.Comment
		open          []string
		// count is what the thread's count says once the change is drawn.
		count string
	}{
		{
			name:   "a comment arriving below",
			before: []core.Comment{composeComment("05", "Draft: ", 0)},
			after:  []core.Comment{composeComment("05", "Draft: ", 0), someoneElse(composeComment("07", "Looks right to me.", 1))},
			open:   []string{"05"}, count: "2 comments",
		},
		{
			// It sorts above the row being typed in, so the thread grows in
			// front of it.
			name:   "a comment arriving above",
			before: []core.Comment{composeComment("05", "Draft: ", 0)},
			after:  []core.Comment{someoneElse(composeComment("03", "Looks right to me.", 1)), composeComment("05", "Draft: ", 0)},
			open:   []string{"05"}, count: "2 comments",
		},
		{
			// Edit open on two comments, typing in the later one, when another
			// clone removes the first comment and the earlier open one. The
			// removed comment's row keeps its old place, which now falls after
			// the row being typed in: the two trade places, and it is the
			// other row that must move.
			name: "two open edit rows trading places",
			before: []core.Comment{
				someoneElse(composeComment("01", "First.", 0)), composeComment("04", "Earlier: ", 1), composeComment("05", "Draft: ", 2),
			},
			after: []core.Comment{composeComment("05", "Draft: ", 2)},
			open:  []string{"04", "05"}, count: "1 comment",
		},
	}
	for _, scenario := range scenarios {
		for _, size := range []struct {
			name          string
			width, height int
			phone         bool
		}{
			{name: "desktop", width: 1280, height: 900},
			{name: "phone", width: 390, height: 844, phone: true},
		} {
			t.Run(scenario.name+"/"+size.name, func(t *testing.T) {
				t.Parallel()
				board := &composeBoard{before: scenario.before, after: scenario.after}
				var result struct {
					Value     string
					Ends      int
					Focused   bool
					SameBox   bool
					Composing bool
					Moved     bool
				}
				openInBrowser(t, board.handler(t), browserPage{
					Width: size.width, Height: size.height, Phone: size.phone, Typing: !size.phone,
					Path: "/tasks/" + composeTaskID,
					Script: `
(async () => {
` + pageGeometryHelpers + `
  const open = ` + string(mustJSON(t, scenario.open)) + `.map((id) => "01J0000000000000000000CM" + id);
  const panel = () => document.querySelector('[data-task-panel="comments"]');
  const row = (id) => panel().querySelector('li.comment[data-comment-id="' + id + '"]');
  const edit = (id) => row(id) && [...row(id).querySelectorAll("button")].find((button) => button.textContent.trim() === "Edit");
  const editor = (id) => row(id) && row(id).querySelector("[data-comment-editor]");
  const count = () => panel().querySelector("[data-panel-count]").textContent;
  await waitFor(() => panel() && open.every(edit), "the reader's own comments with their Edit");
  for (const id of open) {
    edit(id).click();
    await waitFor(() => editor(id), "the edit box for " + id);
  }
  const typing = open[open.length - 1];
  const area = editor(typing);
  area.focus();
  area.setSelectionRange(area.value.length, area.value.length);
  if (document.activeElement !== area) throw new Error("the edit box did not take focus");
  let ends = 0;
  let composing = false;
  area.addEventListener("compositionstart", () => { composing = true; });
  area.addEventListener("compositionend", () => { composing = false; ends++; });
  // The kana for "nihon", half composed.
  await touchInput({ compose: "にほ" });
  if (!composing) throw new Error("the browser did not start a composition");
  // Whether the row being typed in ever leaves the list, even for a moment.
  // Chromium carries focus and a composition through a node moved within its
  // parent, but no standard promises it and an engine that blurs on removal
  // ends the composition there, so the row must not move at all.
  let moved = false;
  new MutationObserver((records) => records.forEach((record) => {
    if ([...record.removedNodes].includes(row(typing))) moved = true;
  })).observe(row(typing).parentElement, { childList: true });
  await fetch("/test/arrive", { method: "POST" });
  await waitFor(() => count() === ` + strconv.Quote(scenario.count) + `, "the change to redraw the thread");
  await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const stillComposing = composing;
  // The reader finishes the word and chooses it.
  await touchInput({ compose: "にほん" });
  await touchInput({ text: "日本" });
  return {
    value: area.value, ends, focused: document.activeElement === area,
    sameBox: editor(typing) === area, composing: stillComposing, moved,
  };
})()`,
				}, &result)
				if result.Moved {
					t.Errorf("the redraw took the row being typed in out of the list and put it back")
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
}
