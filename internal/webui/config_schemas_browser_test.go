package webui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// The settings page's three sub-pages and the relic schema editor, in a real
// browser, over fakes.

// settingsBoard is the phone board's tasks with every settings section, the
// relic reads and the fake's schemas.
func settingsBoard(t *testing.T, fake *schemaFake) http.Handler {
	t.Helper()
	return NewHandler(settingsBoardOptions(t, fake))
}

func settingsBoardOptions(t *testing.T, fake *schemaFake) Options {
	t.Helper()
	options := newPhoneBoard().options(t)
	full := fullSettingsOptions(t)
	options.AddStatus, options.EditStatus, options.RemoveStatus, options.ReorderStatus =
		full.AddStatus, full.EditStatus, full.RemoveStatus, full.ReorderStatus
	options.SetDisplay, options.AddKey, options.EditKey = full.SetDisplay, full.AddKey, full.EditKey
	specRelicFake(t).apply(&options)
	fake.apply(&options)
	return options
}

const settingsHelpers = pageGeometryHelpers + `
const subLinks = () => [...document.querySelectorAll("[data-config-link]")].map((link) => ({
  name: link.dataset.configLink, href: link.getAttribute("href"), current: link.getAttribute("aria-current") || "",
}));
const headerConfigCurrent = () => (document.querySelector("a.header-link[href=\"/config\"]") || {}).getAttribute?.("aria-current") || "";
const headings = () => [...document.querySelectorAll("main .admin__heading")].map((heading) => heading.textContent);
const pageState = () => ({
  path: location.pathname, title: document.title, links: subLinks(), configCurrent: headerConfigCurrent(), headings: headings(),
});
const clickSubLink = async (name, path) => {
  document.querySelector("[data-config-link=\"" + name + "\"]").click();
  await waitFor(() => location.pathname === path && document.querySelector("main [data-config-page]") &&
    document.querySelector("main [data-config-page]").dataset.configPage === name, "the " + name + " sub-page");
};
const schemaRows = () => [...document.querySelectorAll("[data-schema-type]")].map((row) => ({
  type: row.dataset.schemaType,
  version: row.querySelector("[data-schema-version]").textContent,
  builtIn: Boolean(row.querySelector("[data-schema-built-in]")),
}));
const waitForSchemaList = () => waitFor(() => document.querySelector("[data-schema-list]"), "the schema list");
const editorText = () => document.querySelector("[data-schema-text]");
const editorStatus = () => [...document.querySelectorAll("[data-schema-editor-status] p")].map((line) => line.textContent);
const openType = async (type) => {
  await waitForSchemaList();
  document.querySelector("[data-schema-type=\"" + type + "\"] button").click();
  await waitFor(() => editorText(), "the editor for " + type);
};
const button = (caption) => [...document.querySelectorAll("main button")].find((element) => element.textContent === caption);
const type = (element, value) => { element.value = value; element.dispatchEvent(new Event("input", { bubbles: true })); };
`

type settingsPageState struct {
	Path, Title, ConfigCurrent string
	Links                      []struct{ Name, Href, Current string }
	Headings                   []string
}

func (state settingsPageState) current() string {
	for _, link := range state.Links {
		if link.Current == "page" {
			return link.Name
		}
	}
	return ""
}

func TestBrowserSettingsSubPagesNavigateAndLoadAlike(t *testing.T) {
	t.Parallel()
	handler := settingsBoard(t, newSchemaFake())
	var walked struct {
		Steps []settingsPageState
		Board string
	}
	openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/config", Script: settingsHelpers + `
(async () => {
  await waitFor(() => document.querySelector("[data-config-link]"), "the settings page");
  const steps = [pageState()];
  await clickSubLink("board", "/config/board");
  steps.push(pageState());
  await clickSubLink("relics", "/config/relics");
  await waitForSchemaList();
  steps.push(pageState());
  history.back();
  await waitFor(() => location.pathname === "/config/board" && headings().includes("Keys"), "Back to the Board sub-page");
  steps.push(pageState());
  history.back();
  await waitFor(() => location.pathname === "/config" && headings().includes("Statuses"), "Back to the Tasks sub-page");
  steps.push(pageState());
  history.forward();
  await waitFor(() => location.pathname === "/config/board" && headings().includes("Keys"), "Forward to the Board sub-page");
  steps.push(pageState());
  document.querySelector("a.header-link[href=\"/\"]").click();
  await waitFor(() => location.pathname === "/", "the board");
  return { steps, board: headerConfigCurrent() };
})()`}, &walked)

	want := []struct {
		path, title, current string
		headings             []string
	}{
		{"/config", "Tasks · Configuration", "tasks", []string{"Statuses"}},
		{"/config/board", "Board · Configuration", "board", []string{"Board settings", "Keys"}},
		{"/config/relics", "Relics · Configuration", "relics", []string{"Relic schemas"}},
		{"/config/board", "Board · Configuration", "board", []string{"Board settings", "Keys"}},
		{"/config", "Tasks · Configuration", "tasks", []string{"Statuses"}},
		{"/config/board", "Board · Configuration", "board", []string{"Board settings", "Keys"}},
	}
	if len(walked.Steps) != len(want) {
		t.Fatalf("walked %d steps, want %d", len(walked.Steps), len(want))
	}
	for index, step := range walked.Steps {
		expected := want[index]
		if step.Path != expected.path || !strings.HasPrefix(step.Title, expected.title+" · ") || step.current() != expected.current ||
			step.ConfigCurrent != "page" || !slices.Equal(step.Headings, expected.headings) {
			t.Errorf("step %d = %+v, want %+v", index, step, expected)
		}
		var names []string
		for _, link := range step.Links {
			names = append(names, link.Name+" "+link.Href)
		}
		if !slices.Equal(names, []string{"tasks /config/tasks", "board /config/board", "relics /config/relics"}) {
			t.Errorf("step %d sub-links = %v", index, names)
		}
	}
	if walked.Board != "" {
		t.Errorf("the header's Config link is still current on the board: %q", walked.Board)
	}

	// A hard load of each address is the page a click through to it drew.
	for _, expected := range []struct{ path, current string }{
		{"/config/tasks", "tasks"}, {"/config/board", "board"}, {"/config/relics", "relics"},
	} {
		var loaded settingsPageState
		openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: expected.path, Script: settingsHelpers + `
(async () => {
  await waitFor(() => document.querySelector("[data-config-link]") && headings().length > 0, "the settings page");
  return pageState();
})()`}, &loaded)
		var clicked settingsPageState
		for _, step := range walked.Steps {
			if step.current() == expected.current {
				clicked = step
			}
		}
		if loaded.current() != expected.current || loaded.ConfigCurrent != "page" || loaded.Title != clicked.Title ||
			!slices.Equal(loaded.Headings, clicked.Headings) {
			t.Errorf("a hard load of %s = %+v, a click through drew %+v", expected.path, loaded, clicked)
		}
	}
}

func TestBrowserSchemaEditorListsOpensAndShowsAnOlderVersionReadOnly(t *testing.T) {
	t.Parallel()
	var result struct {
		Rows []struct {
			Type, Version string
			BuiltIn       bool
		}
		Text, Shown   string
		Older         string
		OlderReadOnly bool
		TextAfter     string
		SpecText      string
		SpecShown     string
	}
	openInBrowser(t, settingsBoard(t, newSchemaFake()), browserPage{Width: 1440, Height: 900, Path: "/config/relics", Script: settingsHelpers + `
(async () => {
  await waitForSchemaList();
  const rows = schemaRows();
  await openType("note");
  const text = editorText().value;
  const shown = document.querySelector("[data-schema-shown]").textContent;
  type(editorText(), text + "draft");
  const picker = document.querySelector("[data-schema-version-picker]");
  picker.value = "1";
  picker.dispatchEvent(new Event("change", { bubbles: true }));
  await waitFor(() => document.querySelector("[data-schema-older]"), "version 1 shown");
  const older = document.querySelector("[data-schema-older]");
  const result = { rows, text, shown, older: older.value, olderReadOnly: older.readOnly, textAfter: editorText().value };
  // Back to the list, letting the draft go, and into a built-in.
  button("Back to the list").click();
  await waitFor(() => !document.querySelector("[data-schema-confirm]").hidden, "the question about the draft");
  document.querySelector("[data-schema-discard]").click();
  await openType("spec");
  result.specText = editorText().value;
  result.specShown = document.querySelector("[data-schema-shown]").textContent;
  return result;
})()`}, &result)
	if len(result.Rows) != 3 || result.Rows[0].Type != "note" || result.Rows[0].Version != "version 2" || result.Rows[0].BuiltIn ||
		result.Rows[2].Type != "spec" || result.Rows[2].Version != "built in: "+fakeSpecBuiltIn || !result.Rows[2].BuiltIn {
		t.Errorf("rows = %+v", result.Rows)
	}
	if result.Text != "{\n  \"title\": \"two\"\n}\n" || result.Shown != "version 2" {
		t.Errorf("the editor opened on %q (%s)", result.Text, result.Shown)
	}
	if result.Older != "{\n  \"title\": \"one\"\n}\n" || !result.OlderReadOnly {
		t.Errorf("version 1 shown as %q, read-only %t", result.Older, result.OlderReadOnly)
	}
	if result.TextAfter != result.Text+"draft" {
		t.Errorf("showing an older version changed the draft to %q", result.TextAfter)
	}
	if result.SpecText != fakeSpecText || result.SpecShown != "built in: "+fakeSpecBuiltIn {
		t.Errorf("the built-in opened as %q (%s)", result.SpecText, result.SpecShown)
	}
}

func TestBrowserSchemaEditorSavesAndKeepsARefusedText(t *testing.T) {
	t.Parallel()
	fake := newSchemaFake()
	fake.behind = 3
	fake.warnings = []core.Warning{{Code: core.WarningRelicSchemaRenumbered, Message: "the schema for note saved here as version 2 is now version 3; a teammate saved version 2 first"}}
	var result struct {
		Refused, Saved   []string
		RefusedText      string
		SavedText, Shown string
		Created          []string
		CreatedShown     string
	}
	openInBrowser(t, settingsBoard(t, fake), browserPage{Width: 1440, Height: 900, Path: "/config/relics", Script: settingsHelpers + `
(async () => {
  await openType("note");
  type(editorText(), "{not json");
  button("Save").click();
  await waitFor(() => document.querySelector("[data-schema-editor-status]").dataset.kind === "error", "the refusal");
  const result = { refused: editorStatus(), refusedText: editorText().value };
  type(editorText(), "{\"title\": \"three\"}");
  button("Save").click();
  await waitFor(() => editorStatus().some((line) => line.startsWith("Saved")), "the save");
  result.saved = editorStatus();
  result.savedText = editorText().value;
  result.shown = document.querySelector("[data-schema-shown]").textContent;
  // A new schema for a type that has none.
  button("Back to the list").click();
  await waitForSchemaList();
  button("New schema").click();
  await waitFor(() => document.querySelector("[data-schema-type-field]"), "the new schema form");
  type(document.querySelector("[data-schema-type-field]"), "decision");
  type(editorText(), "{}");
  button("Save").click();
  await waitFor(() => editorStatus().some((line) => line.startsWith("Saved")), "the new schema's save");
  result.created = editorStatus();
  result.createdShown = document.querySelector("[data-schema-shown]").textContent;
  return result;
})()`}, &result)
	if !slices.Equal(result.Refused, []string{"schema for note: the file is not JSON"}) || result.RefusedText != "{not json" {
		t.Errorf("a refused save said %q and left %q", result.Refused, result.RefusedText)
	}
	want := []string{
		"Saved note version 3.",
		"3 note relics are behind it; workbook relic migrate moves them to it.",
		fake.warnings[0].Message,
	}
	if !slices.Equal(result.Saved, want) {
		t.Errorf("a save said %q, want %q", result.Saved, want)
	}
	if result.SavedText != "{\"title\": \"three\"}" || result.Shown != "version 3" {
		t.Errorf("after a save the editor holds %q at %q", result.SavedText, result.Shown)
	}
	if len(result.Created) == 0 || result.Created[0] != "Saved decision version 1." || result.CreatedShown != "version 1" {
		t.Errorf("a new schema said %q at %q", result.Created, result.CreatedShown)
	}
	if len(fake.saves) != 3 || fake.saves[1].ExpectedID != "01NOTE2" || fake.saves[2].Type != "decision" || fake.saves[2].ExpectedID != "" {
		t.Errorf("saves = %+v", fake.saves)
	}
}

func TestBrowserSchemaEditorAsksBeforeLeavingUnsavedText(t *testing.T) {
	t.Parallel()
	var result struct {
		Held, Kept, BackHeld, Left string
		Asked, BackAsked           bool
		CleanAsks, DirtyAsks       bool
		DiscardedAsks              bool
		Draft                      string
	}
	openInBrowser(t, settingsBoard(t, newSchemaFake()), browserPage{Width: 1440, Height: 900, Path: "/config", Script: settingsHelpers + `
(async () => {
  await clickSubLink("relics", "/config/relics");
  await openType("spec");
  // Whether a reload or a closed tab would be stopped to ask: a cancelable
  // beforeunload the page cancels.
  const leaving = () => {
    const event = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(event);
    return event.defaultPrevented;
  };
  const cleanAsks = leaving();
  type(editorText(), editorText().value + " ");
  const dirtyAsks = leaving();
  const confirm = () => document.querySelector("[data-schema-confirm]");
  document.querySelector("[data-config-link=\"board\"]").click();
  await waitFor(() => !confirm().hidden, "the question");
  const result = { cleanAsks, dirtyAsks, held: location.pathname, asked: document.activeElement === document.querySelector("[data-schema-keep]") };
  document.querySelector("[data-schema-keep]").click();
  result.kept = location.pathname;
  result.draft = editorText().value.slice(-1);
  history.back();
  await waitFor(() => !confirm().hidden, "the question on Back");
  result.backHeld = location.pathname;
  result.backAsked = true;
  document.querySelector("[data-schema-discard]").click();
  await waitFor(() => location.pathname === "/config" && headings().includes("Statuses"), "Back to the Tasks sub-page");
  result.left = location.pathname;
  result.discardedAsks = leaving();
  return result;
})()`}, &result)
	if result.CleanAsks || !result.DirtyAsks || result.DiscardedAsks {
		t.Errorf("reloading asks first: unedited %t, edited %t, after discarding %t; want false, true, false",
			result.CleanAsks, result.DirtyAsks, result.DiscardedAsks)
	}
	if result.Held != "/config/relics" || !result.Asked || result.Kept != "/config/relics" || result.Draft != " " {
		t.Errorf("a link away from unsaved text = %+v", result)
	}
	if result.BackHeld != "/config/relics" || result.Left != "/config" {
		t.Errorf("Back away from unsaved text = %+v", result)
	}
}

func TestBrowserSchemaEditorOnABoardThatCannotSave(t *testing.T) {
	t.Parallel()
	options := settingsBoardOptions(t, newSchemaFake())
	options.SaveRelicSchema = nil
	var result struct {
		Save, NewSchema bool
		ReadOnly        bool
		Text            string
	}
	openInBrowser(t, NewHandler(options), browserPage{Width: 1440, Height: 900, Path: "/config/relics", Script: settingsHelpers + `
(async () => {
  await waitForSchemaList();
  const newSchema = Boolean(button("New schema"));
  await openType("note");
  return { save: Boolean(button("Save")), newSchema, readOnly: editorText().readOnly, text: editorText().value };
})()`}, &result)
	if result.Save || result.NewSchema || !result.ReadOnly || result.Text == "" {
		t.Errorf("a board that cannot save schemas drew %+v", result)
	}
}

func TestBrowserSettingsSubPagesFitPhoneAndDesktopInBothSchemes(t *testing.T) {
	t.Parallel()
	for _, size := range []struct {
		width, height int
		phone         bool
	}{{400, 844, true}, {1440, 900, false}} {
		for _, path := range []string{"/config", "/config/board", "/config/relics"} {
			for _, scheme := range []string{"light", "dark"} {
				t.Run(fmt.Sprintf("%s-%dx%d-%s", path, size.width, size.height, scheme), func(t *testing.T) {
					t.Parallel()
					var result struct {
						ScrollWidth, InnerWidth int
						EditorRight             int
						Unnamed, ShownHidden    []string
					}
					openInBrowser(t, settingsBoard(t, newSchemaFake()), browserPage{Width: size.width, Height: size.height, Phone: size.phone, Path: path, Script: settingsHelpers + `
(async () => {
  document.documentElement.setAttribute("data-scheme", "` + scheme + `");
  await waitFor(() => headings().length > 0, "the settings page");
  let editorRight = 0;
  if (location.pathname === "/config/relics") {
    await openType("note");
    editorRight = Math.round(editorText().getBoundingClientRect().right);
  }
  const name = (element) => (element.getAttribute("aria-label") || "").trim() ||
    (element.labels && element.labels.length ? [...element.labels].map((label) => label.textContent).join(" ").trim() : "") ||
    element.textContent.trim();
  const unnamed = [...document.querySelectorAll("main a, main button, main select, main input, main textarea")].filter((element) => !name(element)).map((element) => element.outerHTML.slice(0, 120));
  const shownHidden = [...document.querySelectorAll("main [hidden]")].filter((element) => getComputedStyle(element).display !== "none").map((element) => element.outerHTML.slice(0, 120));
  return { scrollWidth: document.documentElement.scrollWidth, innerWidth, editorRight, unnamed, shownHidden };
})()`}, &result)
					if result.ScrollWidth > result.InnerWidth {
						t.Errorf("the page scrolls sideways: %d > %d", result.ScrollWidth, result.InnerWidth)
					}
					if result.EditorRight > result.InnerWidth {
						t.Errorf("the editor runs off the screen: right %d in %d", result.EditorRight, result.InnerWidth)
					}
					if len(result.Unnamed) != 0 {
						t.Errorf("controls without an accessible name: %v", result.Unnamed)
					}
					if len(result.ShownHidden) != 0 {
						t.Errorf("hidden elements are drawn: %v", result.ShownHidden)
					}
				})
			}
		}
	}
}

// heldSchemaFetches is prepended to a page script after settingsHelpers: it
// holds each request whose address and method holdWhen accepts until the test
// lets it go, so the order answers arrive in is the test's.
const heldSchemaFetches = `
const held = [];
let holdWhen = () => false;
const realFetch = window.fetch;
window.fetch = (url, options = {}) => {
  const address = String(url);
  const method = (options.method || "GET").toUpperCase();
  if (!holdWhen(address, method)) return realFetch(url, options);
  return new Promise((resolve, reject) => {
    held.push({ address, method, release: () => realFetch(url, options).then((response) => { resolve(response); return response; }, (error) => { reject(error); throw error; }) });
  });
};
// The answers whose body the page has finished reading. The page reads every
// schema answer with response.json(), and decides what to do with it in the
// same turn, so a read body is the marked state release waits for.
const answered = new WeakSet();
const realJSON = Response.prototype.json;
Response.prototype.json = function () {
  return realJSON.call(this).finally(() => answered.add(this));
};
const waitForHeld = (count) => waitFor(() => held.length >= count, count + " held requests");
// Lets the held request for address go and waits for the page to have taken
// its answer: to have read its body and run what follows that read.
const release = async (address) => {
  const index = held.findIndex((request) => request.address.startsWith(address));
  if (index < 0) throw new Error("nothing held for " + address);
  const [request] = held.splice(index, 1);
  const response = await request.release();
  await waitFor(() => answered.has(response), "the page to read the answer for " + address);
  await new Promise((resolve) => setTimeout(resolve, 0));
};
`

func TestBrowserSchemaEditorDropsAnOpenNobodyIsWaitingFor(t *testing.T) {
	t.Parallel()
	var result struct {
		Typed, TypedHeading  string
		Second, SecondTitle  string
		Reversed, ReversedOf string
		Returned             bool
		ReturnedEditor       bool
	}
	openInBrowser(t, settingsBoard(t, newSchemaFake()), browserPage{Width: 1440, Height: 900, Path: "/config/relics", Script: settingsHelpers + heldSchemaFetches + `
(async () => {
  const openButton = (type) => document.querySelector("[data-schema-type=\"" + type + "\"] button");
  const title = () => document.querySelector("[data-schema-editor] .admin-add__title").textContent;
  holdWhen = (address, method) => method === "GET" && address.startsWith("/api/schemas/");
  const result = {};

  // An Open whose answer comes after New schema and typing.
  await waitForSchemaList();
  openButton("note").click();
  await waitForHeld(1);
  button("New schema").click();
  await waitFor(() => document.querySelector("[data-schema-type-field]"), "the new schema form");
  type(editorText(), "{\"typed\": true}");
  await release("/api/schemas/note");
  result.typed = editorText().value;
  result.typedHeading = title();
  button("Back to the list").click();
  await waitFor(() => !document.querySelector("[data-schema-confirm]").hidden, "the question about the draft");
  document.querySelector("[data-schema-discard]").click();

  // Two Opens in a row, the first answer arriving last.
  await waitForSchemaList();
  openButton("note").click();
  await waitForHeld(1);
  openButton("spec").click();
  await waitForHeld(2);
  await release("/api/schemas/spec");
  await release("/api/schemas/note");
  result.second = editorText().value;
  result.secondTitle = title();
  button("Back to the list").click();

  // The same, the second answer arriving last.
  await waitForSchemaList();
  openButton("spec").click();
  await waitForHeld(1);
  openButton("note").click();
  await waitForHeld(2);
  await release("/api/schemas/note");
  await release("/api/schemas/spec");
  result.reversed = editorText().value;
  result.reversedOf = title();
  button("Back to the list").click();

  // An Open answered after leaving the sub-page and coming back.
  await waitForSchemaList();
  openButton("note").click();
  await waitForHeld(1);
  await clickSubLink("board", "/config/board");
  await clickSubLink("relics", "/config/relics");
  await waitForSchemaList();
  await release("/api/schemas/note");
  result.returned = Boolean(document.querySelector("[data-schema-list]"));
  result.returnedEditor = Boolean(document.querySelector("[data-schema-editor]"));
  return result;
})()`}, &result)
	if result.Typed != "{\"typed\": true}" || result.TypedHeading != "New schema" {
		t.Errorf("a late Open after New schema left %q under %q", result.Typed, result.TypedHeading)
	}
	if result.SecondTitle != "Schema for spec" || result.Second != fakeSpecText {
		t.Errorf("two Opens, the first answered last, left %q under %q", result.Second, result.SecondTitle)
	}
	if result.ReversedOf != "Schema for note" || result.Reversed != "{\n  \"title\": \"two\"\n}\n" {
		t.Errorf("two Opens, the second answered last, left %q under %q", result.Reversed, result.ReversedOf)
	}
	if !result.Returned || result.ReturnedEditor {
		t.Errorf("a late Open after coming back drew the list %t and the editor %t", result.Returned, result.ReturnedEditor)
	}
}

func TestBrowserSchemaSaveFinishedAfterComingBackReportsInThePanel(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			t.Parallel()
			fake := newSchemaFake()
			if refused {
				fake.refuse = core.Errorf(core.CategoryStaleWrite, "the schema for spec has changed")
			}
			var result struct {
				Waiting      []string
				Status       []string
				Kind         string
				Rows         []struct{ Type, Version string }
				EditorStatus bool
			}
			openInBrowser(t, settingsBoard(t, fake), browserPage{Width: 1440, Height: 900, Path: "/config/relics", Script: settingsHelpers + heldSchemaFetches + `
(async () => {
  const panelStatus = () => [...document.querySelectorAll("[data-schema-panel-status] p")].map((line) => line.textContent);
  holdWhen = (address, method) => method === "POST";
  // The built-in saved unchanged: nothing unsaved holds the person there.
  await openType("spec");
  button("Save").click();
  await waitForHeld(1);
  await clickSubLink("board", "/config/board");
  await clickSubLink("relics", "/config/relics");
  await waitForSchemaList();
  const waiting = panelStatus();
  await release("/api/schemas/spec");
  await waitFor(() => !panelStatus().includes("Saving a relic schema."), "the save's outcome");
  await waitFor(() => ` + fmt.Sprint(refused) + ` || schemaRows().some((row) => row.type === "spec" && row.version === "version 1"), "the new version listed");
  return {
    waiting, status: panelStatus(), kind: document.querySelector("[data-schema-panel-status]").dataset.kind,
    rows: schemaRows(), editorStatus: Boolean(document.querySelector("[data-schema-editor-status]")),
  };
})()`}, &result)
			if !slices.Equal(result.Waiting, []string{"Saving a relic schema."}) {
				t.Errorf("coming back during the save said %q", result.Waiting)
			}
			if result.EditorStatus {
				t.Errorf("the editor came back after the save finished")
			}
			if refused {
				if result.Kind != "error" || !slices.Equal(result.Status, []string{"the schema for spec has changed"}) {
					t.Errorf("a refused save said %q (%s)", result.Status, result.Kind)
				}
				return
			}
			if result.Kind != "" || len(result.Status) == 0 || result.Status[0] != "Saved spec version 1." {
				t.Errorf("a save said %q (%s)", result.Status, result.Kind)
			}
			if !slices.ContainsFunc(result.Rows, func(row struct{ Type, Version string }) bool {
				return row.Type == "spec" && row.Version == "version 1"
			}) {
				t.Errorf("rows after the save = %+v", result.Rows)
			}
		})
	}
}
