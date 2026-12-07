package webui

import (
	"testing"
)

// Where the caret goes around a file upload on a task's page, in a real
// browser, where a disabled control really lets go of focus. Add file is
// disabled while a write is in flight, so the caret it held falls to the page
// unless something hands it on.

// attachmentFocusHelpers chooses files the way the browser's picker hands
// them over, holds every write back long enough to act while it is in flight,
// and drops files on the attachments panel.
const attachmentFocusHelpers = sidebarFocusHelpers + `
const fileInput = () => document.querySelector("#attachment-file");
const addFileButton = () => document.querySelector("[data-attachment-file-form] button[type=submit]");
const transfer = (names) => {
  const data = new DataTransfer();
  names.forEach((name) => data.items.add(new File(["bytes of " + name], name, { type: "text/plain" })));
  return data;
};
// What the picker does when the reader chooses: the input's files change and
// it says so. A picker opened before a write began can answer during it, when
// the input is disabled, which is why this does not ask.
const choose = (names) => {
  fileInput().files = transfer(names).files;
  fileInput().dispatchEvent(new Event("change", { bubbles: true }));
};
const pendingNames = () => [...document.querySelectorAll("[data-attachment-pending] .attachment-pending__name")].map((name) => name.textContent);
const holdWrites = () => {
  const realFetch = window.fetch;
  window.fetch = async (url, options = {}) => {
    if ((options.method || "GET") !== "GET") await pause(700);
    return realFetch(url, options);
  };
};
const writing = () => addFileButton().disabled;
`

func TestBrowserPlacesFocusAroundAFileUploadOnTheTaskPage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		refuse bool
		script string
	}{
		{
			// The chooser is put away with the buttons while a write is in
			// flight. A choice a picker hands over anyway, with Add file
			// disabled, puts the caret on the new file's × rather than the
			// page; and the file it chose is still chosen once the upload
			// before it has landed, with the caret on Add file to send it.
			name: "a file chosen during an upload",
			script: `
  holdWrites();
  choose(["first.txt"]);
  if (document.activeElement !== addFileButton()) throw new Error("choosing did not put the caret on Add file: " + describeFocus());
  addFileButton().click();
  await waitFor(writing, "the upload to start");
  const chooserDisabled = fileInput().disabled;
  choose(["second.txt"]);
  const duringUpload = describeFocus();
  await waitFor(() => !writing() && attachmentRows() === 4, "the upload to land");
  await frames();
  return { chooserDisabled, duringUpload, after: describeFocus(), pending: pendingNames() };`,
		},
		{
			// A refused upload hands the caret back to Add file, with the file
			// still chosen, so pressing it again tries again.
			name: "a refused upload", refuse: true,
			script: `
  holdWrites();
  choose(["refused.txt"]);
  addFileButton().click();
  await waitFor(writing, "the upload to start");
  const chooserDisabled = fileInput().disabled;
  await waitFor(() => !writing() && said(), "the refusal");
  await frames();
  return { chooserDisabled, duringUpload: "", after: describeFocus(), pending: pendingNames() };`,
		},
		{
			// A drop sends the dropped file and leaves the one chosen before
			// it chosen, and the caret in the box the reader is typing in.
			name: "a drop beside a chosen file",
			script: `
  choose(["chosen.txt"]);
  const link = document.querySelector("#attachment-url");
  link.focus();
  const section = document.querySelector('[data-task-panel="attachments"]');
  const data = transfer(["dropped.txt"]);
  for (const type of ["dragenter", "dragover", "drop"]) {
    section.dispatchEvent(new DragEvent(type, { bubbles: true, cancelable: true, dataTransfer: data }));
  }
  await waitFor(() => attachmentRows() === 4 && !writing(), "the dropped file to land");
  await frames();
  return { chooserDisabled: false, duringUpload: "", after: describeFocus(), pending: pendingNames() };`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			board := newFocusBoard(false, test.refuse)
			var result struct {
				ChooserDisabled bool
				DuringUpload    string
				After           string
				Pending         []string
			}
			openInBrowser(t, board.handler(t), browserPage{
				Width: 1280, Height: 900,
				Path: "/tasks/" + focusTaskID,
				Script: `
(async () => {
` + attachmentFocusHelpers + `
  await waitFor(() => sidebar() && document.querySelector('[data-task-panel="attachments"] .attachment') && fileInput(), "the sidebar");
` + test.script + `
})()`,
			}, &result)
			switch test.name {
			case "a file chosen during an upload":
				if !result.ChooserDisabled {
					t.Errorf("the file chooser stayed enabled while Add file and Add link were disabled")
				}
				if result.DuringUpload != "Remove second.txt" {
					t.Errorf("a file chosen during the upload put the caret on %q, want its ×", result.DuringUpload)
				}
				if len(result.Pending) != 1 || result.Pending[0] != "second.txt" {
					t.Errorf("once the upload landed, the chosen list is %q, want the file chosen during it", result.Pending)
				}
				if result.After != "BUTTON Add file" {
					t.Errorf("once the upload landed, the caret is on %q, want Add file", result.After)
				}
			case "a refused upload":
				if !result.ChooserDisabled {
					t.Errorf("the file chooser stayed enabled while Add file and Add link were disabled")
				}
				if result.After != "BUTTON Add file" {
					t.Errorf("after a refused upload the caret is on %q, want Add file", result.After)
				}
				if len(result.Pending) != 1 || result.Pending[0] != "refused.txt" {
					t.Errorf("after a refused upload the chosen list is %q, want the refused file", result.Pending)
				}
			default:
				if result.After != "#attachment-url" {
					t.Errorf("after a drop the caret is on %q, want the link box it was in", result.After)
				}
				if len(result.Pending) != 1 || result.Pending[0] != "chosen.txt" {
					t.Errorf("after a drop the chosen list is %q, want the file chosen before it", result.Pending)
				}
			}
		})
	}
}
