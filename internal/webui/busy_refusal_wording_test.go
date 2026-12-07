package webui

import (
	"context"
	"net/http"
	"strconv"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// A save the server could not get to because its shared cache stayed busy is
// refused with the stale-write category a changed task gets, since the next
// step is the same: send it again. Nobody changed the task, though. The card
// says the board was busy (see board_failure_report_test.go); these hold the
// other places a refused save is reported to the same wording: the task's own
// form, a save refused after its form closed, and the open form a refused
// board change corrects.

const (
	busyFormTaskID      = "WB-01J0000000000000000000BZ01"
	busyDetachedTaskID  = "WB-01J0000000000000000000BZ02"
	busyWithdrawnTaskID = "WB-01J0000000000000000000BZ03"
)

// busyRefusal is the error document the board answers a change with when the
// projection cache stayed locked past its wait.
const busyRefusal = `{ format: "workbook.error", version: 1,
  error: { category: "stale-write", message: "cannot begin conditional projection advancement: the projection cache stayed locked by another request or process; nothing was changed, try again" } }`

func busyClientProgram(t *testing.T, path string, task core.Task, body string) string {
	t.Helper()
	tasks := []core.Task{task}
	handler := listHandler(t, func(context.Context) ([]core.Task, error) { return tasks, nil })
	response := request(t, handler, http.MethodGet, path)
	script := renderedClientScript(t, response.Body.String())
	document := mustJSON(t, TasksDocument{
		Format: "workbook.tasks", Version: 1, Tasks: tasks, Presentation: presentationForTasks(tasks),
	})
	return clientDOMHarness(path, string(document)) + script + `
const changedElsewhere = /changed elsewhere/i;
setTimeout(async () => {
` + body + `
}, 0);
`
}

func TestHandlerClientReportsABusyRefusalOnTheTaskFormAsBusy(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	task := clientPlacementTask(busyFormTaskID, "Edited while busy", core.StatusReady, core.PriorityMedium)
	task.Head = "head-1"
	program := busyClientProgram(t, "/tasks/"+task.ID, task, `
  const boardFetch = globalThis.fetch;
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") {
      fetchCalls.push({ url, options });
      return { ok: false, json: async () => (`+busyRefusal+`) };
    }
    return boardFetch(url, options);
  };
  const form = findElement(main, (element) => element.tagName === "FORM");
  const title = findElement(main, (element) => element.id === "task-title");
  title.value = "Renamed here";
  await form.eventListeners.submit({ preventDefault() {} });
  const said = findElement(main, (element) => element.dataset && "saveStatus" in element.dataset).textContent;
  if (changedElsewhere.test(said) || !said.includes("busy")) {
    throw new Error("the form reported a busy refusal as " + JSON.stringify(said));
  }
  if (findElement(main, (element) => element.id === "task-title").value !== "Renamed here") {
    throw new Error("the form lost the reader's edit");
  }
`)
	if output, err := nodeCommand(node, program).CombinedOutput(); err != nil {
		t.Fatalf("execute busy refusal on the task form: %v\n%s", err, output)
	}
}

func TestHandlerClientReportsABusyRefusalAfterTheFormClosedAsBusy(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	task := clientPlacementTask(busyDetachedTaskID, "Left while busy", core.StatusReady, core.PriorityMedium)
	task.Head = "head-1"
	program := busyClientProgram(t, "/tasks/"+task.ID, task, `
  const boardFetch = globalThis.fetch;
  let releaseSave;
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") {
      fetchCalls.push({ url, options });
      return new Promise((resolve) => {
        releaseSave = () => resolve({ ok: false, json: async () => (`+busyRefusal+`) });
      });
    }
    return boardFetch(url, options);
  };
  const form = findElement(main, (element) => element.tagName === "FORM");
  findElement(main, (element) => element.id === "task-title").value = "Renamed here";
  const saving = form.eventListeners.submit({ preventDefault() {} });
  await Promise.resolve();
  const back = findElement(main, (element) => element.tagName === "A" && element.textContent === "Back");
  await documentEventListeners.click({
    target: back, button: 0, defaultPrevented: false,
    metaKey: false, ctrlKey: false, shiftKey: false, altKey: false,
    preventDefault() {}
  });
  releaseSave();
  await saving;
  const reports = findElements(notice, (element) => hasClassToken(element, "notice__report"));
  if (notice.hidden || reports.length !== 1) {
    throw new Error("the detached busy refusal reported nothing: " + JSON.stringify(notice.textContent));
  }
  const copy = findElement(reports[0], (element) => element.tagName === "P").textContent;
  if (changedElsewhere.test(copy) || !copy.includes("busy") || !copy.includes("not saved")) {
    throw new Error("the notice reported a busy refusal as " + JSON.stringify(copy));
  }
  // The task is still there, so the way back to it is offered.
  if (!findElement(reports[0], (element) => element.tagName === "A")) {
    throw new Error("the notice offers no way back to the task");
  }
  const reopen = new TestElement("a");
  reopen.href = "/tasks/" + encodeURIComponent(`+strconv.Quote(task.ID)+`);
  await documentEventListeners.click({
    target: reopen, button: 0, defaultPrevented: false,
    metaKey: false, ctrlKey: false, shiftKey: false, altKey: false,
    preventDefault() {}
  });
  const staged = findElement(main, (element) => element.dataset && "saveStatus" in element.dataset).textContent;
  if (changedElsewhere.test(staged) || !staged.includes("busy")) {
    throw new Error("the task's form, opened again, reported a busy refusal as " + JSON.stringify(staged));
  }
`)
	if output, err := nodeCommand(node, program).CombinedOutput(); err != nil {
		t.Fatalf("execute busy refusal after the form closed: %v\n%s", err, output)
	}
}

func TestHandlerClientReportsABusyBoardRefusalOnTheOpenFormAsBusy(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	task := clientPlacementTask(busyWithdrawnTaskID, "Moved while busy", core.StatusReady, core.PriorityMedium)
	task.Head = "head-1"
	program := busyClientProgram(t, "/", task, `
  const inProgress = boardLists.find((list) => list.dataset.status === "in-progress");
  const dataTransfer = { effectAllowed: "", dropEffect: "", setData() {} };
  const boardFetch = globalThis.fetch;
  let releaseIntent;
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") {
      fetchCalls.push({ url, options });
      return new Promise((resolve) => {
        releaseIntent = () => resolve({ ok: false, json: async () => (`+busyRefusal+`) });
      });
    }
    return boardFetch(url, options);
  };
  const card = boardCard(`+strconv.Quote(task.ID)+`);
  card.rect = { top: 0, bottom: 80 };
  documentEventListeners.dragstart({ target: card, dataTransfer });
  const pending = documentEventListeners.drop({ target: inProgress, clientY: 1, dataTransfer, preventDefault() {} });
  await Promise.resolve();
  documentEventListeners.dragend({ target: card });
  const link = new TestElement("a");
  link.href = "/tasks/" + encodeURIComponent(`+strconv.Quote(task.ID)+`);
  await documentEventListeners.click({
    target: link, button: 0, defaultPrevented: false,
    metaKey: false, ctrlKey: false, shiftKey: false, altKey: false,
    preventDefault() {}
  });
  releaseIntent();
  await pending;
  const said = findElement(main, (element) => element.dataset && "saveStatus" in element.dataset).textContent;
  if (changedElsewhere.test(said) || !said.includes("busy")) {
    throw new Error("the open form reported a busy board refusal as " + JSON.stringify(said));
  }
`)
	if output, err := nodeCommand(node, program).CombinedOutput(); err != nil {
		t.Fatalf("execute busy board refusal on the open form: %v\n%s", err, output)
	}
}

// A busy refusal is followed by a refresh, and someone else may really have
// changed the task in between. The form then re-bases onto that version, and
// says so: telling the reader nobody changed it would send their next save
// onto someone else's version unannounced. The same holds for Delete, which
// otherwise says the board was busy.
func TestHandlerClientReportsABusyRefusalOnTheTaskFormAsAChangeWhenTheTaskMoved(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	task := clientPlacementTask(busyFormTaskID, "Edited while busy", core.StatusReady, core.PriorityMedium)
	task.Head = "head-1"
	elsewhere := task
	elsewhere.Title = "Renamed elsewhere"
	elsewhere.Head = "head-2"
	moved := mustJSON(t, TasksDocument{
		Format: "workbook.tasks", Version: 1, Tasks: []core.Task{elsewhere}, Presentation: presentationForTasks([]core.Task{elsewhere}),
	})
	for _, test := range []struct{ name, act, want string }{
		{"save", `
  const form = findElement(main, (element) => element.tagName === "FORM");
  findElement(main, (element) => element.id === "task-title").value = "Renamed here";
  await form.eventListeners.submit({ preventDefault() {} });`, "That task changed elsewhere. Your edits are kept; save again to apply them to the version the server holds."},
		{"delete", `
  const remove = findElement(main, (element) => element.tagName === "BUTTON" && hasClassToken(element, "delete-button"));
  await remove.eventListeners.click();`, "That task changed elsewhere, so it was not deleted. Press Delete again to delete the version the server now holds."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			program := busyClientProgram(t, "/tasks/"+task.ID, task, `
  const boardFetch = globalThis.fetch;
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") {
      fetchCalls.push({ url, options });
      taskResponse = `+string(moved)+`;
      return { ok: false, json: async () => (`+busyRefusal+`) };
    }
    return boardFetch(url, options);
  };
`+test.act+`
  const said = findElement(main, (element) => element.dataset && "saveStatus" in element.dataset).textContent;
  if (said !== `+strconv.Quote(test.want)+`) {
    throw new Error("a busy refusal of a task that changed meanwhile said " + JSON.stringify(said));
  }
`)
			if output, err := nodeCommand(node, program).CombinedOutput(); err != nil {
				t.Fatalf("execute busy refusal of a moved task: %v\n%s", err, output)
			}
		})
	}
}

func TestHandlerClientReportsABusyDeleteRefusalAsBusy(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	task := clientPlacementTask(busyFormTaskID, "Deleted while busy", core.StatusReady, core.PriorityMedium)
	task.Head = "head-1"
	program := busyClientProgram(t, "/tasks/"+task.ID, task, `
  const boardFetch = globalThis.fetch;
  const writes = [];
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") {
      fetchCalls.push({ url, options });
      writes.push(options.method);
      return { ok: false, json: async () => (`+busyRefusal+`) };
    }
    return boardFetch(url, options);
  };
  const remove = findElement(main, (element) => element.tagName === "BUTTON" && hasClassToken(element, "delete-button"));
  await remove.eventListeners.click();
  const said = findElement(main, (element) => element.dataset && "saveStatus" in element.dataset).textContent;
  if (writes[0] !== "DELETE" || said !== "The board was busy, so the task was not deleted. Press Delete again.") {
    throw new Error("a busy delete refusal (" + JSON.stringify(writes) + ") said " + JSON.stringify(said));
  }
`)
	if output, err := nodeCommand(node, program).CombinedOutput(); err != nil {
		t.Fatalf("execute busy delete refusal: %v\n%s", err, output)
	}
}

// The comment thread and the other panels on a task's page report a busy
// refusal the way the form does: busy, while the refresh that follows finds
// the version the change named; changed elsewhere when it finds another; and
// busy in the notice when the reader left the task before the answer came.
func TestHandlerClientReportsABusyThreadRefusalAsBusy(t *testing.T) {
	t.Parallel()
	node := requireNode(t)
	task := threadPageTask()
	elsewhere := task
	elsewhere.Head = "head-2"
	elsewhere.Title = "Renamed elsewhere"
	moved := threadDocumentJSON(t, []core.Task{elsewhere})
	comment := `
  const area = findElement(panelSection("comments"), (element) => element.tagName === "TEXTAREA");
  area.value = "A remark.";
  const making = submitForm(findElement(panelSection("comments"), (element) => element.tagName === "FORM"));`
	for _, test := range []struct{ name, refuse, act, check string }{
		{name: "nobody changed it", act: comment + `
  await making;`, check: `
  const said = panelStatusText("comments");
  if (said !== "The board was busy, so your comment was not saved. Nobody else changed the task; try again.") throw new Error("a busy refusal said " + JSON.stringify(said));
  if (area.value !== "A remark.") throw new Error("the comment was taken out of the box");`},
		{name: "changed meanwhile", refuse: `taskResponse = ` + moved + `;`, act: comment + `
  await making;`, check: `
  const said = panelStatusText("comments");
  if (!said.startsWith("That task changed elsewhere, so ")) throw new Error("a busy refusal of a task changed meanwhile said " + JSON.stringify(said));`},
		{name: "left the task", act: comment + `
  const back = findElement(main, (element) => element.tagName === "A" && element.textContent === "Back");
  await documentEventListeners.click({ target: back, button: 0, defaultPrevented: false, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, preventDefault() {} });
  release();
  await making;`, check: `
  const copy = notice.textContent;
  if (notice.hidden || /changed elsewhere/.test(copy) || !copy.includes("The board was busy")) throw new Error("the notice reported a busy refusal as " + JSON.stringify(copy));`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			hold := "false"
			if test.name == "left the task" {
				hold = "true"
			}
			program := threadPageProgram(t, []core.Task{task}, `
setTimeout(async () => {
  const boardFetch = globalThis.fetch;
  let release = () => {};
  globalThis.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") {
      fetchCalls.push({ url, options });
      `+test.refuse+`
      const refusal = { ok: false, json: async () => (`+busyRefusal+`) };
      if (!`+hold+`) return refusal;
      return new Promise((resolve) => { release = () => resolve(refusal); });
    }
    return boardFetch(url, options);
  };
`+test.act+`
`+test.check+`
}, 0);
`)
			if output, err := nodeCommand(node, program).CombinedOutput(); err != nil {
				t.Fatalf("execute busy thread refusal: %v\n%s", err, output)
			}
		})
	}
}
