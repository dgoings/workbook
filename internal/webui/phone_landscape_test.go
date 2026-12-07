package webui

import (
	"fmt"
	"strings"
	"testing"
)

// A phone held sideways is a short, wide screen: about 667 by 375 up to 932
// by 430, less the browser's own bars. Laid out as a desktop window that
// size, the header stacks into a column that takes most of the height, the
// board is held to what is left, and the row its cards scroll in comes out a
// few pixels tall or none: the cards are there and no finger can scroll to
// them. These check what a reader actually does there — strokes the screen
// with a finger, column after column — and say every card's title ended up
// somewhere a tap reaches, and every control in the header and the filter
// row can be brought into view and tapped.

type phoneReachReading struct {
	Unfinished string
	PhoneRows  bool
	Columns    []phoneReachColumn
	Unusable   []string
	Small      []string
	Sideways   float64
	Errors     []string
}

type phoneReachColumn struct {
	Status    string
	Cards     int
	Unreached []string
	Strokes   int
}

const phoneReachScript = phoneHelpers + `
(async () => {
  const reading = { Columns: [], Unusable: [], Small: [] };
  try {
    await waitFor(() => document.querySelector(".task-card .task-id-copy") && document.querySelector("[data-updated-text]").textContent !== "Loaded from this checkout", "the board to load");
    await settle();
    const row = document.querySelector("[data-status-tabs]");
    reading.PhoneRows = Boolean(row) && getComputedStyle(row).display !== "none";
    // Whether a tap at the middle of what shows of element lands on it:
    // clipped to the screen and to every ancestor that clips, then checked
    // against whatever is drawn on top there (the row of columns, the
    // notices).
    const reachable = (element) => {
      const rect = element.getBoundingClientRect();
      let top = Math.max(rect.top, 0), bottom = Math.min(rect.bottom, innerHeight);
      let left = Math.max(rect.left, 0), right = Math.min(rect.right, document.documentElement.clientWidth);
      for (let parent = element.parentElement; parent && parent !== document.documentElement; parent = parent.parentElement) {
        const style = getComputedStyle(parent);
        if (style.overflowX === "visible" && style.overflowY === "visible") continue;
        const clip = parent.getBoundingClientRect();
        top = Math.max(top, clip.top); bottom = Math.min(bottom, clip.bottom);
        left = Math.max(left, clip.left); right = Math.min(right, clip.right);
      }
      // A title shows at least a thumb's height of itself, or all of itself.
      if (bottom - top < Math.min(rect.height, 20) - 0.5 || right - left < Math.min(rect.width, 20) - 0.5) return false;
      const hit = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
      return Boolean(hit && element.contains(hit));
    };
    const scrollers = () => [document.scrollingElement, ...document.querySelectorAll("main, .board-view, .board, .column, .task-list")];
    const position = () => scrollers().map((each) => each ? each.scrollTop + "/" + each.scrollLeft : "").join(",");
    const still = async () => {
      for (let quiet = 0, last = position(), waited = 0; quiet < 6 && waited < 120; waited++) {
        await new Promise((resolve) => requestAnimationFrame(resolve));
        const now = position();
        if (now === last) quiet++; else { quiet = 0; last = now; }
      }
    };
    const columns = [...document.querySelectorAll(".column")].filter((column) => column.querySelector("[data-status]"));
    for (const column of columns) {
      const status = column.querySelector("[data-status]").dataset.status;
      window.scrollTo(0, 0);
      scrollers().forEach((each) => { if (each && each !== document.scrollingElement) each.scrollTop = 0; });
      await settle();
      if (reading.PhoneRows) {
        // The tap is a real touch, and on a loaded machine the page can take
        // a while to answer it, or miss it while it is still drawing. The
        // strokes below mean nothing until this column is the one shown, so
        // the reader taps again, as a person would, and waits for it.
        const tab = row.querySelector('[data-status-tab="' + status + '"]');
        const shown = () => tab.getAttribute("aria-pressed") === "true" && column.getClientRects().length > 0;
        for (let taps = 0; taps < 4 && !shown(); taps++) {
          await tap(tab);
          for (let waited = 0; waited < 40 && !shown(); waited++) await new Promise((resolve) => setTimeout(resolve, 50));
        }
        await waitFor(shown, "the " + status + " column to be shown after its tab was tapped");
        window.scrollTo(0, 0);
        await still();
      }
      const titles = [...column.querySelectorAll(".task-card h3 a")];
      const seen = new Set();
      const look = () => titles.forEach((title, index) => { if (reachable(title)) seen.add(index); });
      look();
      let strokes = 0;
      for (let unmoved = 0; seen.size < titles.length && unmoved < 2 && strokes < 60; strokes++) {
        // A finger drawn up the middle of the column, below the header's
        // half of the screen: where a reader holding a phone sideways puts
        // a thumb to see more of the column.
        const list = column.querySelector(".task-list").getBoundingClientRect();
        const x = Math.min(Math.max((Math.max(list.left, 0) + Math.min(list.right, innerWidth)) / 2, 10), innerWidth - 10);
        const y = innerHeight * 0.7;
        const before = position();
        await touchInput({ x, y, dy: -innerHeight * 0.35, steps: 8 });
        await still();
        look();
        if (position() === before) unmoved++; else unmoved = 0;
      }
      reading.Columns.push({
        Status: status, Cards: titles.length, Strokes: strokes,
        Unreached: titles.filter((_, index) => !seen.has(index)).map((title) => title.closest(".task-card").dataset.taskId || title.textContent.trim()),
      });
    }
    // Every control in the header and the filter row can be scrolled to
    // and takes a tap where it is drawn.
    for (const root of [document.querySelector(".app-header"), document.querySelector("[data-filter-row]")]) {
      if (!root) continue;
      for (const control of controls(root)) {
        control.scrollIntoView({ block: "center", inline: "nearest" });
        await settle();
        if (!reachable(control)) reading.Unusable.push(describe(control));
      }
      reading.Small.push(...smallTargets(root));
    }
    reading.Sideways = sideways();
  } catch (error) {
    reading.Unfinished = String(error && error.stack || error);
  }
  reading.Errors = window.__errors;
  return reading;
})()
`

// phoneReachSizes are phones held sideways — a small one, a common one and a
// wide one — and one phone held upright, whose layout has to stay as it was.
// A shorter screen still, 568 by 260, is left to
// phone_notices_short_test.go: stroking through seven columns 90px at a time
// took the driver past its minute on the macOS runner.
var phoneReachSizes = []struct{ width, height int }{{667, 375}, {844, 390}, {932, 430}, {390, 844}}

// Held sideways, a phone reaches every card in every column with a finger,
// and every control in the header and the filter row with a tap.
func TestBrowserPhoneReachesEveryCardHeldSideways(t *testing.T) {
	t.Parallel()
	for _, size := range phoneReachSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			t.Parallel()
			board := newPhoneBoardWith(sevenPhoneStatuses)
			var reading phoneReachReading
			openInBrowser(t, board.handler(t), browserPage{
				Width: size.width, Height: size.height, Phone: true, Path: "/",
				BeforeLoad: phoneWatch, Script: phoneReachScript, Screenshot: phoneShot("reach", size.width, size.height),
			}, &reading)
			if reading.Unfinished != "" {
				t.Fatalf("the reader could not finish: %s", reading.Unfinished)
			}
			if !reading.PhoneRows {
				t.Errorf("at %dx%d with a finger the board is laid out as a desktop's, not a phone's", size.width, size.height)
			}
			if len(reading.Columns) != len(sevenPhoneStatuses) {
				t.Errorf("the reader went through %d columns, want %d", len(reading.Columns), len(sevenPhoneStatuses))
			}
			for _, column := range reading.Columns {
				if column.Cards == 0 {
					t.Errorf("column %s has no cards to reach", column.Status)
				}
				if len(column.Unreached) > 0 {
					t.Errorf("column %s: %d of %d cards never came within a tap after %d strokes: %s",
						column.Status, len(column.Unreached), column.Cards, column.Strokes, strings.Join(column.Unreached, ", "))
				}
			}
			if len(reading.Unusable) > 0 {
				t.Errorf("header and filter controls a tap cannot reach: %s", strings.Join(reading.Unusable, "; "))
			}
			if len(reading.Small) > 0 {
				t.Errorf("header and filter controls a thumb cannot hit:\n%s", strings.Join(reading.Small, "\n"))
			}
			if reading.Sideways > 0 {
				t.Errorf("the board scrolls sideways by %.1fpx", reading.Sideways)
			}
			if len(reading.Errors) > 0 {
				t.Errorf("the page threw %v", reading.Errors)
			}
		})
	}
}
