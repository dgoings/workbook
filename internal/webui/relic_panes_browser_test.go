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
