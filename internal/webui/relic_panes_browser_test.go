package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dgoings/workbook/internal/core"
)

// The relic pages' two panes — a sidebar listing the relics beside the relic
// that is open — in a real browser, over fakes.

const (
	paneAlpha   = "WB-R-01M8EW0000ALPHA00000000001"
	paneBeta    = "WB-R-01M8EW0000BETA000000000002"
	paneGamma   = "WB-R-01M8EW0000GAMMA00000000003"
	paneDelta   = "WB-R-01M8EW0000DELTA00000000004"
	paneEpsilon = "WB-R-01M8EW0000EPSILON000000005"
	paneAlphaP1 = "01M8EVZ9BQ20NDMR0F09K3AL01"
	paneAlphaP2 = "01M8EVZ9BQ20NDMR0F09K3AL02"
	paneBetaP1  = "01M8EVZ9BQ20NDMR0F09K3BE01"
	paneBetaP2  = "01M8EVZ9BQ20NDMR0F09K3BE02"
)

// panesFake is five relics. Alpha was changed last. Beta and Gamma were
// changed at the same moment, so the ID orders them. Gamma is the only memo:
// no board code names that type. Delta is retired and Epsilon deleted.
func panesFake(t *testing.T) *relicPageFake {
	t.Helper()
	at := func(hours int) time.Time { return pageRelicStamp.Add(time.Duration(hours) * time.Hour) }
	build := func(id, title, kind string, updated time.Time, parts ...core.RelicDocumentPart) core.RelicDocument {
		created := pageRelicStamp
		return core.RelicDocument{Format: core.RelicDocumentFormat, Version: 1, ID: id, Head: "h-" + id, Title: title, Type: kind,
			Author: "writer@example.com", CreatedAt: &created, UpdatedAt: &updated, Parts: parts}
	}
	part := func(id, heading string) core.RelicDocumentPart {
		return core.RelicDocumentPart{ID: id, Type: "section", Fields: map[string]json.RawMessage{"heading": rawJSON(t, heading)}}
	}
	alpha := build(paneAlpha, "Alpha spec", "spec", at(5), part(paneAlphaP1, "Alpha goals"), part(paneAlphaP2, "Alpha limits"))
	alpha.Links = []core.RelicDocumentLink{
		{RelicLink: core.RelicLink{ID: "a1", From: paneAlphaP1, To: core.RelicLinkTarget{Relic: paneBeta, Part: paneBetaP2}, Rel: "builds-on"}},
		{RelicLink: core.RelicLink{ID: "a2", To: core.RelicLinkTarget{Relic: paneGamma}, Rel: "mentions"}},
	}
	beta := build(paneBeta, "Beta plan", "plan", at(3), part(paneBetaP1, "Beta steps"), part(paneBetaP2, "Beta risks"))
	gamma := build(paneGamma, "Gamma memo", "memo", at(3))
	delta := build(paneDelta, "Delta spec", "spec", at(1))
	delta.Retired = true
	epsilon := build(paneEpsilon, "Epsilon note", "note", at(2))
	epsilon.Deleted = true
	fake := &relicPageFake{documents: []core.RelicDocument{alpha, beta, gamma, delta, epsilon}}
	fake.summaries = summariesOf(fake.documents)
	return fake
}

// summariesOf is what the list says of each document.
func summariesOf(documents []core.RelicDocument) []core.RelicSummary {
	var summaries []core.RelicSummary
	for _, document := range documents {
		summaries = append(summaries, core.RelicSummary{ID: document.ID, Head: document.Head, Title: document.Title, Type: document.Type,
			Author: document.Author, Retired: document.Retired, Deleted: document.Deleted,
			CreatedAt: *document.CreatedAt, UpdatedAt: *document.UpdatedAt, Parts: len(document.Parts)})
	}
	return summaries
}

// panesHandler is the phone board with the fake's relics, counting the lists
// the board asks for, and the relics it opens.
func panesHandler(t *testing.T, fake *relicPageFake) (http.Handler, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	options := newPhoneBoard().options(t)
	fake.apply(&options)
	lists, shows := new(atomic.Int64), new(atomic.Int64)
	list, show := options.ListRelics, options.ShowRelic
	options.ListRelics = func(ctx context.Context) ([]core.RelicSummary, error) {
		lists.Add(1)
		return list(ctx)
	}
	options.ShowRelic = func(ctx context.Context, id string, removed bool) (core.RelicDocument, error) {
		shows.Add(1)
		return show(ctx, id, removed)
	}
	return NewHandler(options), lists, shows
}

// relicPaneHelpers is what the pane tests' scripts reach for, beside the
// relic page's.
const relicPaneHelpers = relicPageHelpers + `
const sidebar = () => document.querySelector("[data-relic-sidebar]");
const sideRows = () => [...document.querySelectorAll("[data-relic-sidebar] [data-relic-row]")];
const sideIDs = () => sideRows().map((row) => row.dataset.relicRow);
const sideCurrent = () => [...document.querySelectorAll("[data-relic-sidebar] a[aria-current=\"true\"]")].map((link) => link.closest("[data-relic-row]").dataset.relicRow);
const waitForSidebar = () => waitFor(() => sidebar() && sidebar().dataset.relicSidebarState === "ready", "the sidebar to be ready");
const shows = (title) => waitFor(() => relicState() === "ready" && relicView().querySelector("h2").textContent === title, "the relic view to show " + title);
const where = () => location.pathname + location.search;
`

func TestBrowserRelicSidebarOpensARelicAndStays(t *testing.T) {
	t.Parallel()
	handler, lists, _ := panesHandler(t, panesFake(t))
	var result struct {
		Empty, Heading, RowText        string
		Before, After, Current         []string
		Address                        string
		ListKept, RowKept, ShellInMain bool
		AriaCurrentOnRow               bool
	}
	openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/relics", Script: relicPaneHelpers + `
(async () => {
  await waitForRelicState("ready");
  await waitForSidebar();
  const empty = relicView().textContent;
  const before = sideIDs();
  const rowText = sideRows()[0].textContent;
  const list = sidebar().querySelector("ul");
  const row = sideRows()[1];
  row.querySelector("a").click();
  await shows("Beta plan");
  return {
    empty, before, rowText, after: sideIDs(), address: where(), current: sideCurrent(),
    listKept: list.isConnected && sidebar().querySelector("ul") === list,
    rowKept: row.isConnected && sideRows()[1] === row,
    shellInMain: document.querySelector("main").firstElementChild === document.querySelector("[data-relic-shell]"),
    ariaCurrentOnRow: row.hasAttribute("aria-current"),
    heading: relicView().querySelector("h2").textContent,
  };
})()`}, &result)
	if !strings.Contains(result.Empty, "Choose a relic from the list.") {
		t.Errorf("with nothing open the main panel says %q", result.Empty)
	}
	// Newest change first; Beta and Gamma tie, so the ID orders them.
	if want := []string{paneAlpha, paneBeta, paneGamma}; !slices.Equal(result.Before, want) {
		t.Errorf("sidebar order = %v, want %v", result.Before, want)
	}
	for _, want := range []string{"Alpha spec", "spec"} {
		if !strings.Contains(result.RowText, want) {
			t.Errorf("a sidebar row says %q, want %q in it", result.RowText, want)
		}
	}
	if result.Address != "/relics/"+paneBeta || !slices.Equal(result.Current, []string{paneBeta}) {
		t.Errorf("opened %q with %v marked", result.Address, result.Current)
	}
	if !slices.Equal(result.Before, result.After) {
		t.Errorf("the sidebar was %v and is %v", result.Before, result.After)
	}
	if !result.ListKept || !result.RowKept || !result.ShellInMain {
		t.Errorf("the sidebar was drawn again: list kept %v, row kept %v, shell in main %v", result.ListKept, result.RowKept, result.ShellInMain)
	}
	if result.AriaCurrentOnRow {
		t.Error("aria-current is on the row, not on its link")
	}
	if got := lists.Load(); got != 1 {
		t.Errorf("the board listed the relics %d times, want 1", got)
	}
}

// manyRelicsFake is count relics of three types, the highest-numbered changed
// last, none with a part.
func manyRelicsFake(count int) *relicPageFake {
	kinds := []string{"spec", "plan", "memo"}
	fake := &relicPageFake{}
	for index := range count {
		created, updated := pageRelicStamp, pageRelicStamp.Add(time.Duration(index)*time.Minute)
		fake.documents = append(fake.documents, core.RelicDocument{Format: core.RelicDocumentFormat, Version: 1,
			ID: manyRelicID(index), Head: fmt.Sprintf("h-%d", index), Title: fmt.Sprintf("Relic number %04d", index),
			Type: kinds[index%len(kinds)], Author: "writer@example.com", CreatedAt: &created, UpdatedAt: &updated})
	}
	fake.summaries = summariesOf(fake.documents)
	return fake
}
func manyRelicID(index int) string { return fmt.Sprintf("WB-R-01M8EW0000MANY%010d", index) }

// A hard load of a relic's address scrolls the sidebar to its row. Opening
// another from the sidebar leaves the sidebar where it is.
func TestBrowserRelicSidebarScrollsToTheOpenRelicOnALoadAndKeepsItAfter(t *testing.T) {
	t.Parallel()
	handler, _, _ := panesHandler(t, manyRelicsFake(300))
	// Index 20 is among the oldest, so it is near the bottom of the list.
	opened := manyRelicID(20)
	var result struct {
		Scrolled, ScrolledAfter     float64
		RowTop, RowBottom           float64
		BoxTop, BoxBottom           float64
		Marked                      []string
		NextMarked                  []string
		Next                        string
		NextWasInView, ShellScrolls bool
	}
	openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/relics/" + opened, Script: relicPaneHelpers + `
(async () => {
  await waitForRelicState("ready");
  await waitForSidebar();
  const scroll = document.querySelector("[data-relic-sidebar-scroll]");
  await waitFor(() => scroll.scrollTop > 0, "the sidebar to scroll to the open relic");
  const row = document.querySelector("[data-relic-row=\"` + opened + `\"]").getBoundingClientRect();
  const box = scroll.getBoundingClientRect();
  const scrolled = scroll.scrollTop;
  const marked = sideCurrent();
  // The row just above the open one, which is in view.
  const next = sideRows()[sideRows().findIndex((item) => item.dataset.relicRow === "` + opened + `") - 1];
  const nextBox = next.getBoundingClientRect();
  const inView = nextBox.top >= box.top && nextBox.bottom <= box.bottom;
  next.querySelector("a").click();
  await waitFor(() => location.pathname === "/relics/" + next.dataset.relicRow, "the next relic's address");
  await waitForRelicState("ready");
  await waitFor(() => sideCurrent()[0] === next.dataset.relicRow, "the next row to be marked");
  return {
    scrolled, scrolledAfter: scroll.scrollTop, rowTop: row.top, rowBottom: row.bottom, boxTop: box.top, boxBottom: box.bottom,
    marked, nextMarked: sideCurrent(), next: next.dataset.relicRow, nextWasInView: inView,
    shellScrolls: document.querySelector("main").scrollTop !== 0,
  };
})()`}, &result)
	if result.Scrolled <= 0 || result.RowTop < result.BoxTop || result.RowBottom > result.BoxBottom {
		t.Errorf("the open row is at %.0f-%.0f in a list showing %.0f-%.0f (scrolled %.0f)",
			result.RowTop, result.RowBottom, result.BoxTop, result.BoxBottom, result.Scrolled)
	}
	if !slices.Equal(result.Marked, []string{opened}) || !slices.Equal(result.NextMarked, []string{result.Next}) {
		t.Errorf("marked %v, then %v for %s", result.Marked, result.NextMarked, result.Next)
	}
	if !result.NextWasInView {
		t.Fatal("the row clicked was not in view, so this tests nothing")
	}
	if result.ScrolledAfter != result.Scrolled {
		t.Errorf("the sidebar was scrolled to %.0f and a click on a visible row moved it to %.0f", result.Scrolled, result.ScrolledAfter)
	}
}

// A relic's history and its diffs are drawn in the main panel, with the
// sidebar beside them and the relic marked.
func TestBrowserRelicHistoryAndDiffDrawBesideTheSidebar(t *testing.T) {
	t.Parallel()
	fake := panesFake(t)
	shown := historyOf(2)
	shown.Relic.ID = paneAlpha
	history := &historyFake{history: shown, diff: core.RelicDiff{Relic: paneAlpha, To: core.RelicDiffPoint{Version: historyVersion(2)}}}
	options := newPhoneBoard().options(t)
	fake.apply(&options)
	history.apply(&options)
	type step struct {
		Address, Heading string
		Current, Rows    []string
		SidebarKept      bool
		Open             string
	}
	var result struct{ History, Diff step }
	openInBrowser(t, NewHandler(options), browserPage{Width: 1440, Height: 900, Path: "/relics/" + paneAlpha + "/history?type=spec", Script: relicPaneHelpers + `
(async () => {
  await waitForRelicState("ready");
  await waitForSidebar();
  const list = sidebar().querySelector("ul");
  const at = () => ({
    address: where(), heading: relicView().querySelector("h2").textContent, current: sideCurrent(), rows: sideIDs(),
    sidebarKept: sidebar().querySelector("ul") === list, open: document.querySelector("[data-relic-shell]").dataset.relicOpen,
  });
  const history = at();
  document.querySelector("a[data-relic-compare]").click();
  await waitFor(() => location.pathname.endsWith("/diff"), "the diff");
  await waitForRelicState("ready");
  return { history, diff: at() };
})()`}, &result)
	for name, got := range map[string]step{"history": result.History, "diff": result.Diff} {
		if !slices.Equal(got.Current, []string{paneAlpha}) || !got.SidebarKept || got.Open != "true" {
			t.Errorf("%s: marked %v, sidebar kept %v, open %q", name, got.Current, got.SidebarKept, got.Open)
		}
		// The type filter is carried to every address, and narrows the sidebar.
		if !strings.HasSuffix(got.Address, "type=spec") || !slices.Equal(got.Rows, []string{paneAlpha}) {
			t.Errorf("%s: address %q, rows %v", name, got.Address, got.Rows)
		}
	}
	if !strings.HasPrefix(result.History.Heading, "History of") {
		t.Errorf("the history's heading = %q", result.History.Heading)
	}
}

// The type menu is built from the types the list holds, so a type no board
// code names is offered, and choosing it narrows the sidebar without closing
// the relic that is open.
func TestBrowserRelicSidebarTypeFilterOffersEveryTypeAndKeepsTheOpenRelic(t *testing.T) {
	t.Parallel()
	handler, lists, _ := panesHandler(t, panesFake(t))
	var result struct {
		Options                       []string
		Rows                          []string
		Address, OpenAddress, Heading string
		Marked                        []string
		AfterBack, AfterForward       []string
		BackAddress, ForwardAddress   string
		BackSelected, ForwardSelected string
		Count                         string
	}
	openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/relics/" + paneBeta, Script: relicPaneHelpers + `
(async () => {
  await shows("Beta plan");
  await waitForSidebar();
  const select = document.querySelector("[data-relic-filter=\"type\"]");
  const options = [...select.options].map((option) => option.value);
  select.value = "memo";
  select.dispatchEvent(new Event("change", { bubbles: true }));
  await waitFor(() => location.search === "?type=memo", "the address to name the type");
  const rows = sideIDs();
  const openAddress = location.pathname;
  const marked = sideCurrent();
  const count = document.querySelector("[data-relic-count]").textContent;
  const heading = relicView().querySelector("h2").textContent;
  history.back();
  await waitFor(() => location.search === "", "Back to every type");
  const afterBack = sideIDs();
  const backSelected = select.value;
  history.forward();
  await waitFor(() => location.search === "?type=memo", "Forward to the memos");
  return { options, rows, address: location.pathname + location.search, openAddress, heading, marked, count,
    afterBack, backSelected, backAddress: "", afterForward: sideIDs(), forwardSelected: select.value, forwardAddress: location.search };
})()`}, &result)
	if want := []string{"", "memo", "plan", "spec"}; !slices.Equal(result.Options, want) {
		t.Errorf("type menu = %q, want %q", result.Options, want)
	}
	if !slices.Equal(result.Rows, []string{paneGamma}) || result.Count != "1 of 3 relics" {
		t.Errorf("the memos are %v, counted %q", result.Rows, result.Count)
	}
	// Beta is not a memo and stays open, though its row is not in the list.
	if result.OpenAddress != "/relics/"+paneBeta || result.Heading != "Beta plan" || len(result.Marked) != 0 {
		t.Errorf("the open relic is at %q showing %q, marked %v", result.OpenAddress, result.Heading, result.Marked)
	}
	if result.Address != "/relics/"+paneBeta+"?type=memo" {
		t.Errorf("address = %q", result.Address)
	}
	if !slices.Equal(result.AfterBack, []string{paneAlpha, paneBeta, paneGamma}) || result.BackSelected != "" {
		t.Errorf("after Back the sidebar is %v with type %q", result.AfterBack, result.BackSelected)
	}
	if !slices.Equal(result.AfterForward, []string{paneGamma}) || result.ForwardSelected != "memo" {
		t.Errorf("after Forward the sidebar is %v with type %q", result.AfterForward, result.ForwardSelected)
	}
	if got := lists.Load(); got != 1 {
		t.Errorf("narrowing by type listed the relics %d times, want 1", got)
	}
}

func TestBrowserRelicSidebarSearchNarrowsTitlesAsTheReaderTypes(t *testing.T) {
	t.Parallel()
	handler, lists, shows_ := panesHandler(t, panesFake(t))
	type state struct {
		Rows             []string
		Count, Empty     string
		EmptyShown       bool
		Address, Heading string
		Entries          int
		Input            string
		ClearShown       bool
	}
	var result struct {
		Typed, Mixed, Unmatched, Cleared, Author state
		Focus                                    string
		Grew                                     int
		SearchLabel                              string
		Marked                                   []string
		OpenWhileSearching                       string
	}
	openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/relics/" + paneBeta, Script: relicPaneHelpers + `
(async () => {
  await shows("Beta plan");
  await waitForSidebar();
  const search = document.querySelector("[data-relic-search]");
  const clear = document.querySelector("[data-relic-search-clear]");
  const type = (value) => { search.value = value; search.dispatchEvent(new Event("input", { bubbles: true })); };
  const at = () => ({
    rows: sideIDs(), count: document.querySelector("[data-relic-count]").textContent,
    empty: document.querySelector("[data-relic-empty]").textContent, emptyShown: !document.querySelector("[data-relic-empty]").hidden,
    address: location.pathname + location.search, heading: relicView().querySelector("h2").textContent,
    entries: history.length, input: search.value, clearShown: !clear.hidden,
  });
  const labelled = search.labels.length === 1 ? search.labels[0].textContent : "";
  const start = history.length;
  type("a");
  type("alp");
  type("ALPHA");
  const typed = at();
  type("e");
  const mixed = at();
  type("zzz");
  const unmatched = at();
  // A relic's author is not in its title.
  type("writer@example.com");
  const author = at();
  const marked = sideCurrent();
  type("ALPHA");
  clear.click();
  const cleared = at();
  return { typed, mixed, unmatched, author, cleared, focus: document.activeElement === search ? "search" : "other",
    searchLabel: labelled, marked, openWhileSearching: relicView().querySelector("h2").textContent, grew: history.length - start };
})()`}, &result)
	if !slices.Equal(result.Typed.Rows, []string{paneAlpha}) || result.Typed.Count != "1 of 3 relics" {
		t.Errorf("ALPHA shows %v counted %q", result.Typed.Rows, result.Typed.Count)
	}
	if result.Typed.Address != "/relics/"+paneBeta+"?q=ALPHA" {
		t.Errorf("address while searching = %q", result.Typed.Address)
	}
	// Every title has an e; with nothing left out, the count says so.
	if !slices.Equal(result.Mixed.Rows, []string{paneAlpha, paneBeta, paneGamma}) || result.Mixed.Count != "3 relics" {
		t.Errorf("e shows %v counted %q", result.Mixed.Rows, result.Mixed.Count)
	}
	if len(result.Unmatched.Rows) != 0 || !result.Unmatched.EmptyShown || result.Unmatched.Empty != "No relics match." ||
		result.Unmatched.Count != "0 of 3 relics" {
		t.Errorf("no match shows %v, empty %q shown %v, counted %q", result.Unmatched.Rows, result.Unmatched.Empty, result.Unmatched.EmptyShown, result.Unmatched.Count)
	}
	if len(result.Author.Rows) != 0 {
		t.Errorf("a search for an author found %v: only titles are searched", result.Author.Rows)
	}
	if !result.Typed.ClearShown || result.Cleared.ClearShown {
		t.Errorf("the clear control is shown %v while there is text and %v after it", result.Typed.ClearShown, result.Cleared.ClearShown)
	}
	if !slices.Equal(result.Cleared.Rows, []string{paneAlpha, paneBeta, paneGamma}) || result.Cleared.Input != "" ||
		result.Cleared.Address != "/relics/"+paneBeta || result.Focus != "search" {
		t.Errorf("after clearing: rows %v, input %q, address %q, focus in %s", result.Cleared.Rows, result.Cleared.Input, result.Cleared.Address, result.Focus)
	}
	if result.Grew != 0 {
		t.Errorf("typing added %d history entries, want none", result.Grew)
	}
	if result.SearchLabel != "Search titles" {
		t.Errorf("the search field is labelled %q", result.SearchLabel)
	}
	if result.OpenWhileSearching != "Beta plan" || len(result.Marked) != 0 {
		t.Errorf("searching closed the open relic: it shows %q, marked %v", result.OpenWhileSearching, result.Marked)
	}
	if got := lists.Load(); got != 1 {
		t.Errorf("searching listed the relics %d times, want 1", got)
	}
	if got := shows_.Load(); got != 1 {
		t.Errorf("searching read the open relic %d times, want 1", got)
	}
}

// A hard load of any relic address restores the sidebar's filters from the
// address, and every page of the relic carries them.
func TestBrowserRelicAddressesRestoreTheSidebarOnAHardLoad(t *testing.T) {
	t.Parallel()
	handler, _, _ := panesHandler(t, panesFake(t))
	type view struct {
		Rows, Marked                []string
		Type, Search, Address, Open string
		Retired, Deleted            bool
		Count, Heading              string
	}
	for _, test := range []struct {
		name, path string
		rows       []string
		marked     []string
		retired    bool
		deleted    bool
		typed      string
		search     string
		open       string
	}{
		{"list", "/relics?deleted=1&q=note", []string{paneEpsilon}, nil, false, true, "", "note", "false"},
		{"relic", "/relics/" + paneAlpha + "?type=spec&retired=1&q=spec", []string{paneAlpha, paneDelta}, []string{paneAlpha}, true, false, "spec", "spec", "true"},
		{"part", "/relics/" + paneBeta + "/parts/" + paneBetaP2 + "?q=a", []string{paneAlpha, paneBeta, paneGamma}, []string{paneBeta}, false, false, "", "a", "true"},
		{"history", "/relics/" + paneAlpha + "/history?type=spec&q=alp", []string{paneAlpha}, []string{paneAlpha}, false, false, "spec", "alp", "true"},
		{"diff", "/relics/" + paneAlpha + "/diff?type=spec&q=alp", []string{paneAlpha}, []string{paneAlpha}, false, false, "spec", "alp", "true"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var result struct {
				View view
				Open string
			}
			handler := handler
			if test.name == "history" || test.name == "diff" {
				fake := panesFake(t)
				shown := historyOf(2)
				shown.Relic.ID = paneAlpha
				options := newPhoneBoard().options(t)
				fake.apply(&options)
				(&historyFake{history: shown, diff: core.RelicDiff{Relic: paneAlpha, To: core.RelicDiffPoint{Version: historyVersion(2)}}}).apply(&options)
				handler = NewHandler(options)
			}
			openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: test.path, Script: relicPaneHelpers + `
(async () => {
  await waitForRelicState("ready");
  await waitForSidebar();
  return { view: {
    rows: sideIDs(), marked: sideCurrent(),
    type: document.querySelector("[data-relic-filter=\"type\"]").value,
    search: document.querySelector("[data-relic-search]").value,
    retired: document.querySelector("[data-relic-filter=\"retired\"]").checked,
    deleted: document.querySelector("[data-relic-filter=\"deleted\"]").checked,
    address: location.pathname + location.search,
  }, open: document.querySelector("[data-relic-shell]").dataset.relicOpen };
})()`}, &result)
			if !slices.Equal(result.View.Rows, test.rows) || !slices.Equal(result.View.Marked, test.marked) {
				t.Errorf("rows %v marked %v, want %v marked %v", result.View.Rows, result.View.Marked, test.rows, test.marked)
			}
			if result.View.Type != test.typed || result.View.Search != test.search || result.View.Retired != test.retired ||
				result.View.Deleted != test.deleted || result.Open != test.open {
				t.Errorf("controls %+v, open %q", result.View, result.Open)
			}
			if result.View.Address != test.path {
				t.Errorf("the address became %q, want %q", result.View.Address, test.path)
			}
		})
	}
}

// A link from a relic to another relic or to a part of one opens it in the
// main panel, and the sidebar stays and marks it. The links are real
// addresses, and a click carries the sidebar's filters to the address.
func TestBrowserRelicLinksOpenInTheMainPanelBesideTheSidebar(t *testing.T) {
	t.Parallel()
	handler, lists, _ := panesHandler(t, panesFake(t))
	var result struct {
		Part, Whole                          string
		ToPart, ToWhole                      string
		PartCurrent, PartMarked, WholeMarked []string
		Kept                                 bool
		PartTop, Height                      float64
		Heading, WholeHeading                string
	}
	openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/relics/" + paneAlpha + "?q=a", Script: relicPaneHelpers + `
(async () => {
  await shows("Alpha spec");
  await waitForSidebar();
  const list = sidebar().querySelector("ul");
  const linkTo = (rel) => [...relicView().querySelectorAll("[data-relic-link]")].find((item) => item.textContent.includes(rel)).querySelector("a");
  const part = linkTo("builds-on");
  const whole = linkTo("mentions");
  const hrefs = [part.getAttribute("href"), whole.getAttribute("href")];
  part.click();
  await shows("Beta plan");
  const section = partSection("` + paneBetaP2 + `");
  const result = {
    part: hrefs[0], whole: hrefs[1], toPart: location.pathname + location.search,
    partCurrent: [...document.querySelectorAll("[data-relic-part][aria-current=\"true\"]")].map((element) => element.dataset.relicPart),
    partMarked: sideCurrent(), kept: sidebar().querySelector("ul") === list,
    partTop: section.getBoundingClientRect().top, height: innerHeight, heading: relicView().querySelector("h2").textContent,
  };
  history.back();
  await shows("Alpha spec");
  linkTo("mentions").click();
  await shows("Gamma memo");
  result.toWhole = location.pathname + location.search;
  result.wholeMarked = sideCurrent();
  result.wholeHeading = relicView().querySelector("h2").textContent;
  result.kept = result.kept && sidebar().querySelector("ul") === list;
  return result;
})()`}, &result)
	if result.Part != "/relics/"+paneBeta+"/parts/"+paneBetaP2 || result.Whole != "/relics/"+paneGamma {
		t.Errorf("the links are %q and %q", result.Part, result.Whole)
	}
	if result.ToPart != "/relics/"+paneBeta+"/parts/"+paneBetaP2+"?q=a" || result.ToWhole != "/relics/"+paneGamma+"?q=a" {
		t.Errorf("the clicks went to %q and %q", result.ToPart, result.ToWhole)
	}
	if !slices.Equal(result.PartCurrent, []string{paneBetaP2}) || result.PartTop < 0 || result.PartTop >= result.Height {
		t.Errorf("the part is marked %v and at %.0f of %.0f", result.PartCurrent, result.PartTop, result.Height)
	}
	if !slices.Equal(result.PartMarked, []string{paneBeta}) || !slices.Equal(result.WholeMarked, []string{paneGamma}) {
		t.Errorf("the sidebar marks %v then %v", result.PartMarked, result.WholeMarked)
	}
	if !result.Kept {
		t.Error("the sidebar was drawn again")
	}
	if got := lists.Load(); got != 1 {
		t.Errorf("following links listed the relics %d times, want 1", got)
	}
}

// A task's link to a relic lands in the same two-pane view.
func TestBrowserTaskLinkToARelicOpensItBesideTheSidebar(t *testing.T) {
	t.Parallel()
	fake := panesFake(t)
	options := newPhoneBoard().options(t)
	fake.apply(&options)
	options.TaskRelics = func(_ context.Context, taskID string) (string, []core.TaskRelicLink, []core.Warning, error) {
		return taskID, []core.TaskRelicLink{{Relic: paneBeta, Title: "Beta plan", Type: "plan", Part: paneBetaP2, PartType: "section", Link: "t1", Rel: "specifies"}}, nil, nil
	}
	var result struct {
		Href, Address string
		Marked, Rows  []string
		Open          string
		Current       []string
	}
	openInBrowser(t, NewHandler(options), browserPage{Width: 1440, Height: 900, Path: "/tasks/" + phoneTaskID, Script: relicPaneHelpers + `
(async () => {
  await waitFor(() => document.querySelector("[data-task-relic] a"), "the task's relic");
  const link = document.querySelector("[data-task-relic] a");
  const href = link.getAttribute("href");
  link.click();
  await shows("Beta plan");
  await waitForSidebar();
  return { href, address: location.pathname + location.search, marked: sideCurrent(), rows: sideIDs(),
    open: document.querySelector("[data-relic-shell]").dataset.relicOpen,
    current: [...document.querySelectorAll("[data-relic-part][aria-current=\"true\"]")].map((element) => element.dataset.relicPart) };
})()`}, &result)
	if want := "/relics/" + paneBeta + "/parts/" + paneBetaP2; result.Href != want || result.Address != want {
		t.Errorf("the task's link is %q and went to %q, want %q", result.Href, result.Address, want)
	}
	if !slices.Equal(result.Marked, []string{paneBeta}) || len(result.Rows) != 3 || result.Open != "true" ||
		!slices.Equal(result.Current, []string{paneBetaP2}) {
		t.Errorf("marked %v of %v, open %q, part %v", result.Marked, result.Rows, result.Open, result.Current)
	}
}

// On a phone one pane shows at a time: the list across the width, or the relic
// across the width with a way back to the list that keeps its filters.
func TestBrowserRelicPanesShowOneAtATimeOnAPhone(t *testing.T) {
	t.Parallel()
	handler, _, _ := panesHandler(t, panesFake(t))
	type pane struct {
		Sidebar, View, Back            bool
		SidebarWidth, ViewWidth, Inner float64
		ScrollWidth                    float64
		Rows                           []string
		BackHref                       string
		Address                        string
	}
	var result struct{ List, Relic, Returned pane }
	openInBrowser(t, handler, browserPage{Width: 400, Height: 800, Phone: true, Path: "/relics?q=a", Script: relicPaneHelpers + `
(async () => {
  await waitForRelicState("ready");
  await waitForSidebar();
  const shown = (element) => element.getClientRects().length > 0;
  const back = () => document.querySelector("[data-relic-list-link]");
  const at = () => ({
    sidebar: shown(sidebar()), view: shown(relicView()), back: shown(back()),
    sidebarWidth: sidebar().getBoundingClientRect().width, viewWidth: relicView().getBoundingClientRect().width,
    inner: innerWidth, scrollWidth: document.documentElement.scrollWidth,
    rows: sideIDs(), backHref: back().getAttribute("href"), address: location.pathname + location.search,
  });
  const list = at();
  sideRows()[1].querySelector("a").click();
  await shows("Beta plan");
  const relic = at();
  back().click();
  await waitFor(() => location.pathname === "/relics", "the list");
  await waitForRelicState("ready");
  return { list, relic, returned: at() };
})()`}, &result)
	if !result.List.Sidebar || result.List.View || result.List.Back {
		t.Errorf("the list shows sidebar %v, relic %v, back link %v", result.List.Sidebar, result.List.View, result.List.Back)
	}
	if result.List.SidebarWidth < result.List.Inner-40 {
		t.Errorf("the list is %.0f wide in %.0f", result.List.SidebarWidth, result.List.Inner)
	}
	if result.Relic.Sidebar || !result.Relic.View || !result.Relic.Back || result.Relic.ViewWidth < result.Relic.Inner-40 {
		t.Errorf("the relic shows sidebar %v, relic %v (%.0f of %.0f), back link %v", result.Relic.Sidebar, result.Relic.View,
			result.Relic.ViewWidth, result.Relic.Inner, result.Relic.Back)
	}
	if result.Relic.BackHref != "/relics?q=a" || result.Relic.Address != "/relics/"+paneBeta+"?q=a" {
		t.Errorf("the relic is at %q with the way back %q", result.Relic.Address, result.Relic.BackHref)
	}
	if !result.Returned.Sidebar || result.Returned.View || result.Returned.Address != "/relics?q=a" ||
		!slices.Equal(result.Returned.Rows, []string{paneAlpha, paneBeta, paneGamma}) {
		t.Errorf("back at the list: %+v", result.Returned)
	}
	for name, got := range map[string]pane{"list": result.List, "relic": result.Relic, "returned": result.Returned} {
		if got.ScrollWidth > got.Inner {
			t.Errorf("%s scrolls sideways: %.0f > %.0f", name, got.ScrollWidth, got.Inner)
		}
	}
}

// With two thousand relics the sidebar draws and narrows without a stall. The
// cost is compared between two sizes rather than against a clock: a list eight
// times as long may cost about eight times as much, and not many times that.
func TestBrowserRelicSidebarScalesLinearly(t *testing.T) {
	t.Parallel()
	type cost struct{ Draw, Filter float64 }
	measure := func(count int) cost {
		handler, _, _ := panesHandler(t, manyRelicsFake(count))
		var result struct {
			Draw, Filter float64
			Narrowed     int
		}
		openInBrowser(t, handler, browserPage{Width: 1440, Height: 900, Path: "/relics", Script: relicPaneHelpers + `
(async () => {
  await waitForRelicState("ready");
  await waitForSidebar();
  const navigation = performance.getEntriesByType("navigation")[0];
  const draw = performance.now() - navigation.startTime;
  const search = document.querySelector("[data-relic-search]");
  const scroll = document.querySelector("[data-relic-sidebar-scroll]");
  const start = performance.now();
  for (const query of ["r", "re", "rel", "relic", "relic number 00", "relic number 001", "number 0019", ""]) {
    search.value = query;
    search.dispatchEvent(new Event("input", { bubbles: true }));
    void scroll.offsetHeight;
  }
  const filter = performance.now() - start;
  search.value = "number 0019";
  search.dispatchEvent(new Event("input", { bubbles: true }));
  return { draw, filter, narrowed: sideRows().length };
})()`}, &result)
		if result.Narrowed != 1 {
			t.Errorf("%d relics: %d rows after narrowing to one title", count, result.Narrowed)
		}
		t.Logf("%d relics: drawn %.0f ms after navigation start, eight narrowings %.0f ms", count, result.Draw, result.Filter)
		return cost{result.Draw, result.Filter}
	}
	small, large := measure(250), measure(2000)
	// Generous: the runners are slow and share their cores. A quadratic list
	// would cost sixty-four times as much for eight times the relics.
	if large.Filter > 5000 || large.Draw > 20000 {
		t.Errorf("2000 relics take %.0f ms to draw and %.0f ms to narrow eight times", large.Draw, large.Filter)
	}
	if floor := max(small.Filter, 100); large.Filter > floor*40 {
		t.Errorf("narrowing 2000 relics took %.0f ms against %.0f ms for 250: more than linear", large.Filter, small.Filter)
	}
	if floor := max(small.Draw, 200); large.Draw > floor*40 {
		t.Errorf("drawing 2000 relics took %.0f ms against %.0f ms for 250: more than linear", large.Draw, small.Draw)
	}
}
