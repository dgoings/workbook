package webui

import (
	"fmt"
	"strings"
	"testing"
)

// A phone with its keyboard up, or held sideways, is about 400px tall, and
// the header and the filter row take more than half of that before the row of
// columns. With all three notices showing, the notices' box is held to the
// room under the row while the page is at its top, so the row is never drawn
// underneath it; every notice can still be scrolled whole into view inside
// the box; and a notice that appears in a box already full is scrolled into
// view there, rather than left peeking at its bottom edge.

type phoneShortNoticesReading struct {
	Unfinished   string
	Viewport     float64
	RowBottom    float64
	BoxTop       float64
	BoxBottom    float64
	Overflowing  bool
	Whole        []string
	NotWhole     []string
	LastTop      float64
	LastBottom   float64
	BoxTopAtLast float64
	BoxEndAtLast float64
	TabTapped    bool
	Errors       []string
}

const phoneShortNoticesScript = phoneHelpers + `
(async () => {
  const reading = { Viewport: innerHeight, Whole: [], NotWhole: [] };
  try {
    await waitFor(() => document.querySelector(".task-card .task-id-copy") && document.querySelector("[data-updated-text]").textContent !== "Loaded from this checkout", "the board to load");
    await settle();
    const box = document.querySelector("[data-notices]");
    const row = document.querySelector("[data-status-tabs]");
    const failure = document.querySelector("[data-notice]");
    failure.innerHTML = '<div class="notice__report"><p>Task WB-1 was not saved: the disk is full.</p><a href="/">Open task</a><button type="button">Dismiss</button></div>';
    failure.hidden = false;
    document.querySelector("[data-held-change-notice]").hidden = false;
    await pause(200);
    // The last notice appears in a box that is already full.
    const last = document.querySelector("[data-vocabulary-notice]");
    last.hidden = false;
    await pause(400);
    await settle();
    const lastRect = last.getBoundingClientRect(), boxRect = box.getBoundingClientRect();
    reading.LastTop = lastRect.top; reading.LastBottom = lastRect.bottom;
    reading.BoxTopAtLast = boxRect.top; reading.BoxEndAtLast = boxRect.bottom;
    window.scrollTo(0, 0);
    await settle();
    reading.RowBottom = row.getBoundingClientRect().bottom;
    reading.BoxTop = box.getBoundingClientRect().top;
    reading.BoxBottom = box.getBoundingClientRect().bottom;
    reading.Overflowing = box.scrollHeight > box.clientHeight + 0.5;
    // A tap on the row, with the page at its top and the notices up, reaches
    // the row.
    const doing = document.querySelector('[data-status-tab="doing"]');
    const at = doing.getBoundingClientRect();
    const hit = document.elementFromPoint(at.left + at.width / 2, at.top + at.height / 2);
    reading.TabTapped = Boolean(hit && doing.contains(hit));
    for (const notice of [...box.children].filter((each) => !each.hidden)) {
      const name = notice.hasAttribute("data-notice") ? "failure" : notice.hasAttribute("data-held-change-notice") ? "held" : "vocabulary";
      box.scrollTop += notice.getBoundingClientRect().top - box.getBoundingClientRect().top;
      await settle();
      const inner = notice.getBoundingClientRect(), outer = box.getBoundingClientRect();
      const whole = inner.height <= outer.height + 0.5 ? inner.top >= outer.top - 0.5 && inner.bottom <= outer.bottom + 0.5 : inner.top >= outer.top - 0.5;
      (whole ? reading.Whole : reading.NotWhole).push(name + " " + inner.top.toFixed(1) + "-" + inner.bottom.toFixed(1) + " in " + outer.top.toFixed(1) + "-" + outer.bottom.toFixed(1));
    }
  } catch (error) {
    reading.Unfinished = String(error && error.message || error);
  }
  reading.Errors = window.__errors;
  return reading;
})()
`

func TestBrowserPhoneThreeNoticesLeaveTheRowClearOnAShortScreen(t *testing.T) {
	t.Parallel()
	for _, size := range []struct{ width, height int }{{360, 400}, {844, 390}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			t.Parallel()
			var reading phoneShortNoticesReading
			openInBrowser(t, newPhoneBoard().handler(t), browserPage{
				Width: size.width, Height: size.height, Phone: true, Path: "/",
				BeforeLoad: phoneWatch, Script: phoneShortNoticesScript, Screenshot: phoneShot("short-notices", size.width, size.height),
			}, &reading)
			if reading.Unfinished != "" {
				t.Fatalf("the reader could not finish: %s", reading.Unfinished)
			}
			t.Logf("at %dx%d the row ends at %.1f and the notices run %.1f-%.1f", size.width, size.height, reading.RowBottom, reading.BoxTop, reading.BoxBottom)
			if reading.RowBottom > reading.BoxTop+0.5 || !reading.TabTapped {
				t.Errorf("with the page at its top the row of columns ends at %.1f, under notices from %.1f (a tap on it reaches it: %v)", reading.RowBottom, reading.BoxTop, reading.TabTapped)
			}
			if reading.BoxBottom < reading.Viewport-0.5 || reading.BoxBottom > reading.Viewport+0.5 {
				t.Errorf("the notices end at %.1f on a %.0fpx screen", reading.BoxBottom, reading.Viewport)
			}
			if !reading.Overflowing {
				t.Errorf("three notices fit a box of %.1fpx without scrolling, so this checked nothing", reading.BoxBottom-reading.BoxTop)
			}
			if len(reading.NotWhole) > 0 || len(reading.Whole) != 3 {
				t.Errorf("notices that cannot be scrolled whole into view: %s (whole: %v)", strings.Join(reading.NotWhole, "; "), reading.Whole)
			}
			if reading.LastTop < reading.BoxTopAtLast-0.5 || reading.LastBottom > reading.BoxEndAtLast+0.5 {
				if reading.LastTop > reading.BoxTopAtLast+0.5 || reading.LastBottom-reading.LastTop <= reading.BoxEndAtLast-reading.BoxTopAtLast {
					t.Errorf("the notice that appeared last is at %.1f-%.1f in a box at %.1f-%.1f: it only peeks", reading.LastTop, reading.LastBottom, reading.BoxTopAtLast, reading.BoxEndAtLast)
				}
			}
			if len(reading.Errors) > 0 {
				t.Errorf("the page threw %v", reading.Errors)
			}
		})
	}
}
