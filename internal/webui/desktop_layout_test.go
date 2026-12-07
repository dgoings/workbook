package webui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The board at two desktop sizes, held to a recording of how it is laid out.
// TestBrowserPhoneRulesStayBelowTheBreakpoint compares a page with the phone
// rules and the same page with them taken out, which cannot see a rule meant
// for a phone that was written outside the phone query: it is in both pages.
// This compares the page with what it was when the recording was made, so any
// change to the desktop layout, from anywhere, fails it until the recording
// is made again on purpose.
//
// What is recorded is the layout's specification rather than its geometry:
// for every element the page draws, in document order, its tag and classes,
// whether it can be dragged, and the computed values of the properties that
// lay it out — display, position and its offsets, the flex and grid
// properties, overflow, width, height and their limits, padding, margin and
// border widths (the one value read as drawn, which is 0 for a side with no
// border style), box sizing, and, where they differ from the parent's, font
// size, weight, line height and white space. Computed values, read through the
// Typed OM (computedStyleMap), are what the stylesheet says once lengths are
// in pixels: `auto` stays `auto` and a percentage stays a percentage, so none
// of it is a measured rectangle. A few values still follow the machine: a
// length in container units follows the rendered height of the header, and
// so the fonts.
//
// So this catches a changed display, position, flex or grid setup, overflow,
// size or limit, padding, margin or border, a font size, an element drawn or
// no longer drawn, and a card that stops dragging. It does not catch a
// change of color or decoration, a change that only moves text (letter
// spacing, alignment, a different font), or a change that only some text
// content would show.
//
// To record it again after changing the desktop layout on purpose:
//
//	WORKBOOK_TEST_RECORD_DESKTOP_LAYOUT=1 go test ./internal/webui -run TestBrowserDesktopLayoutMatchesTheRecording
//
// and read the diff of testdata/desktop-layout before committing it. The
// recording in this commit was made from main before the phone layout
// existed, and this branch's page matches it line for line.
//
// The comparison runs where WORKBOOK_TEST_DESKTOP_LAYOUT is set, which CI
// does on ubuntu-24.04 (see .github/workflows/ci.yml). Its first run on
// another machine found three things in the recording that followed the
// machine rather than the page, and the check now holds each still:
//
//   - The Dark Mode switch's knob follows the machine's light or dark
//     setting, so the page is shown with prefers-color-scheme: dark, which is
//     what the recording was made with, whatever the machine says.
//   - A length in container query units, such as a task page's 100cqh,
//     resolves by the rendered height of the header and so by the machine's
//     fonts. The page names every declaration in those units and the
//     comparison leaves their computed value out, on both sides, and compares
//     everything else on that line.
//   - One Chrome build writes a computed `align-items` as `flow-end` and
//     another as `flex-end`. Nothing smooths that over: the recording follows
//     the Chrome current when it was made, and a Chrome that writes the other
//     spelling fails the check until it is recorded again.
//
// To run it by hand when a change touches the board's styles:
//
//	WORKBOOK_TEST_DESKTOP_LAYOUT=1 go test ./internal/webui -run TestBrowserDesktopLayoutMatchesTheRecording
//
// If it differs before your change too, record it again from main first.

// desktopLayoutScript lists every element the page draws, one line each.
const desktopLayoutScript = pageGeometryHelpers + `
(async () => {
  const creating = location.pathname === "/tasks/new";
  const onTask = !creating && location.pathname.startsWith("/tasks/");
  await waitFor(() => creating ? document.querySelector("#task-title")
    : onTask ? document.querySelector(".task-sidebar") && document.querySelector("[data-change-list]") && document.querySelector(".comment")
    : document.querySelector(".task-card .task-id-copy") && document.querySelector("[data-updated-text]").textContent !== "Loaded from this checkout", "the route to be drawn");
  await new Promise((resolve) => setTimeout(resolve, 300));
  // Each property, with the value it is left out at because nearly every
  // element has it.
  const laid = {
    "position": "static", "top": "auto", "right": "auto", "bottom": "auto", "left": "auto", "float": "none",
    "flex-direction": "row", "flex-wrap": "nowrap", "flex-grow": "0", "flex-shrink": "1", "flex-basis": "auto", "order": "0",
    "align-items": "normal", "align-self": "auto", "justify-content": "normal", "justify-self": "auto",
    "grid-template-columns": "none", "grid-template-rows": "none", "grid-auto-flow": "row", "grid-auto-columns": "auto", "grid-auto-rows": "auto",
    "grid-column-start": "auto", "grid-column-end": "auto", "grid-row-start": "auto", "grid-row-end": "auto",
    "row-gap": "normal", "column-gap": "normal", "overflow-x": "visible", "overflow-y": "visible",
    "width": "auto", "height": "auto", "min-width": "auto", "min-height": "auto", "max-width": "none", "max-height": "none",
    "padding-top": "0px", "padding-right": "0px", "padding-bottom": "0px", "padding-left": "0px",
    "margin-top": "0px", "margin-right": "0px", "margin-bottom": "0px", "margin-left": "0px",
    "box-sizing": "content-box", "z-index": "auto",
  };
  // The declarations whose value is in container query units, as
  // [selector, property]: what they compute to follows the size of the
  // container, which on a task's page follows the header's rendered height and
  // so the machine's fonts. The lines they land on are answered beside the
  // layout, for the comparison to leave the value out of.
  const containerRelative = [];
  const collect = (rules) => {
    for (const rule of rules) {
      if (rule.selectorText && rule.style) {
        for (const property of rule.style) {
          if (/\dcq(w|h|i|b|min|max)\b/.test(rule.style.getPropertyValue(property))) containerRelative.push([rule.selectorText, property]);
        }
      }
      if (rule.cssRules) collect(rule.cssRules);
    }
  };
  for (const sheet of document.styleSheets) collect(sheet.cssRules);
  const relative = [];
  // Inherited, so written only where an element changes them.
  const inherited = ["font-size", "font-weight", "line-height", "white-space", "visibility"];
  const value = (map, property) => { const found = map.get(property); return found ? found.toString() : ""; };
  const lines = [];
  const walk = (element, depth, parentMap) => {
    const map = element.computedStyleMap();
    const drawn = element.getClientRects().length > 0;
    if (drawn) {
      const name = element.tagName.toLowerCase() + (typeof element.className === "string" && element.className.trim() ? "." + element.className.trim().split(/\s+/).join(".") : "");
      const facts = ["display:" + value(map, "display")];
      for (const [property, usual] of Object.entries(laid)) {
        const shown = value(map, property);
        if (shown !== usual) facts.push(property + ":" + shown);
      }
      // A border's width as drawn, which is 0 where the side has no border
      // style: the Typed OM reports the width the side would have.
      const style = getComputedStyle(element);
      for (const side of ["top", "right", "bottom", "left"]) {
        const width = style.getPropertyValue("border-" + side + "-width");
        if (width !== "0px") facts.push("border-" + side + "-width:" + width);
      }
      for (const property of inherited) {
        const shown = value(map, property);
        if (!parentMap || shown !== value(parentMap, property)) facts.push(property + ":" + shown);
      }
      if (element.draggable) facts.push("draggable");
      for (const [selector, property] of containerRelative) {
        if (property in laid && element.matches(selector)) relative.push([lines.length, property]);
      }
      lines.push(" ".repeat(depth) + name + " " + facts.join(" "));
    }
    for (const child of element.children) walk(child, drawn ? depth + 1 : depth, drawn ? map : parentMap);
  };
  walk(document.body, 0, null);
  return { layout: lines.join("\n") + "\n", relative };
})()
`

// desktopLayout is what desktopLayoutScript answers: the layout, which is what
// is recorded, and the lines and properties whose value is container-relative.
type desktopLayout struct {
	Layout   string
	Relative []containerRelativeFact
}

// containerRelativeFact is one property on one line (from 0) of a layout whose
// declared value is in container query units.
type containerRelativeFact struct {
	Line     int
	Property string
}

func (fact *containerRelativeFact) UnmarshalJSON(data []byte) error {
	var pair [2]any
	if err := json.Unmarshal(data, &pair); err != nil {
		return err
	}
	line, isLine := pair[0].(float64)
	property, isProperty := pair[1].(string)
	if !isLine || !isProperty {
		return fmt.Errorf("a container-relative fact is [line, property], not %s", data)
	}
	fact.Line, fact.Property = int(line), property
	return nil
}

// withoutContainerRelativeValues is layout with the value of every fact in
// relative written as "container-relative", so two machines whose fonts give
// a container a different height compare equal there and nowhere else. A
// value is taken to run to the next space, which holds for the lengths these
// compute to.
func withoutContainerRelativeValues(layout string, relative []containerRelativeFact) string {
	lines := strings.Split(layout, "\n")
	for _, fact := range relative {
		if fact.Line < 0 || fact.Line >= len(lines) {
			continue
		}
		line := lines[fact.Line]
		marker := " " + fact.Property + ":"
		at := strings.Index(line, marker)
		if at < 0 {
			continue
		}
		start := at + len(marker)
		end := strings.IndexByte(line[start:], ' ')
		if end < 0 {
			end = len(line) - start
		}
		lines[fact.Line] = line[:start] + "container-relative" + line[start+end:]
	}
	return strings.Join(lines, "\n")
}

// desktopLayoutSizes are the desktop windows the board is recorded at.
var desktopLayoutSizes = []struct{ width, height int }{{1280, 800}, {1440, 900}}

func desktopLayoutRecording(route string, width, height int) string {
	return filepath.Join("testdata", "desktop-layout", fmt.Sprintf("%s-%dx%d.txt", route, width, height))
}

func TestBrowserDesktopLayoutMatchesTheRecording(t *testing.T) {
	t.Parallel()
	record := os.Getenv("WORKBOOK_TEST_RECORD_DESKTOP_LAYOUT") != ""
	if !record && os.Getenv("WORKBOOK_TEST_DESKTOP_LAYOUT") == "" {
		t.Skip("compares against a recording made with one browser build; set WORKBOOK_TEST_DESKTOP_LAYOUT=1 to run it")
	}
	for _, size := range desktopLayoutSizes {
		for _, route := range phoneLayoutRoutes {
			t.Run(fmt.Sprintf("%s-%dx%d", route.name, size.width, size.height), func(t *testing.T) {
				t.Parallel()
				var answer desktopLayout
				openInBrowser(t, newPhoneBoard().handler(t), browserPage{
					Width: size.width, Height: size.height, Path: route.path, Script: desktopLayoutScript, ColorScheme: "dark",
				}, &answer)
				layout := answer.Layout
				name := desktopLayoutRecording(route.name, size.width, size.height)
				if record {
					if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(name, []byte(layout), 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				recorded, err := os.ReadFile(name)
				if err != nil {
					t.Fatalf("read the recorded layout (record it with WORKBOOK_TEST_RECORD_DESKTOP_LAYOUT=1): %v", err)
				}
				want := withoutContainerRelativeValues(strings.ReplaceAll(string(recorded), "\r\n", "\n"), answer.Relative)
				if layout = withoutContainerRelativeValues(layout, answer.Relative); layout != want {
					t.Errorf("%s at %dx%d is not laid out as recorded in %s; first difference:\n%s\nIf the desktop layout changed on purpose, record it again with WORKBOOK_TEST_RECORD_DESKTOP_LAYOUT=1 and read the diff.",
						route.path, size.width, size.height, name, firstLineDifference(want, layout))
				}
			})
		}
	}
}

// The masking leaves out the value of a container-relative property and
// nothing else: not the same property on another line, not another property
// on that line.
func TestDesktopLayoutComparisonLeavesOutOnlyContainerRelativeValues(t *testing.T) {
	t.Parallel()
	layout := "body display:flex height:800px\n div.screen display:flex min-height:766.812px box-sizing:border-box\n div.other min-height:10px\n div.last min-height:5.5px"
	relative := []containerRelativeFact{{Line: 1, Property: "min-height"}, {Line: 3, Property: "min-height"}, {Line: 9, Property: "min-height"}, {Line: 0, Property: "width"}}
	want := "body display:flex height:800px\n div.screen display:flex min-height:container-relative box-sizing:border-box\n div.other min-height:10px\n div.last min-height:container-relative"
	if got := withoutContainerRelativeValues(layout, relative); got != want {
		t.Errorf("withoutContainerRelativeValues =\n%s\nwant\n%s", got, want)
	}
	var fact containerRelativeFact
	if err := json.Unmarshal([]byte(`[20, "min-height"]`), &fact); err != nil || fact != (containerRelativeFact{Line: 20, Property: "min-height"}) {
		t.Errorf("decoding [20, \"min-height\"] gave %+v, %v", fact, err)
	}
	if err := json.Unmarshal([]byte(`["min-height", 20]`), &fact); err == nil {
		t.Error("a fact with its line and property swapped was decoded")
	}
}

// firstLineDifference names the first line at which got departs from want,
// with the lines around it.
func firstLineDifference(want, got string) string {
	wanted, gotten := strings.Split(want, "\n"), strings.Split(got, "\n")
	for index := 0; index < len(wanted) || index < len(gotten); index++ {
		var w, g string
		if index < len(wanted) {
			w = wanted[index]
		}
		if index < len(gotten) {
			g = gotten[index]
		}
		if w != g {
			return fmt.Sprintf("line %d\n  recorded: %s\n  now:      %s", index+1, w, g)
		}
	}
	return "none"
}
