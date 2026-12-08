package webui

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// The header's route links sit on the title's baseline at every width the
// board is laid out for. They once hung from the bottom of the title's box
// instead, a few pixels below its letters, and on a phone, where each link is
// a 44px target with its word in the middle, well above them.

var headerBaselineSizes = []struct {
	width, height int
	phone         bool
}{{1440, 900, false}, {1280, 800, false}, {800, 600, false}, {844, 390, true}, {360, 740, true}, {390, 844, true}, {430, 932, true}}

type headerBaselineReading struct {
	Title float64
	Links []struct {
		Text     string
		Baseline float64
	}
	// TitleBlock and Lead are the heights of the eyebrow and title together
	// and of the row that holds them beside the links.
	TitleBlock, Lead float64
	Sideways         float64
	Errors           []string
}

const headerBaselineScript = phoneHelpers + `
(async () => {
  await waitFor(() => document.querySelector(".app-header h1") && document.querySelector(".header-link"), "the header");
  await settle();
  const lead = document.querySelector(".app-header__lead");
  const heights = { TitleBlock: lead.firstElementChild.getBoundingClientRect().height, Lead: lead.getBoundingClientRect().height };
  // An empty inline-block sits on the baseline of the line it is in, so its
  // bottom edge is where the letters before it stand. The text and the mark
  // go in one span, so a link that is a flex container still has one item.
  const baseline = (element) => {
    const span = document.createElement("span");
    span.textContent = element.textContent;
    const mark = document.createElement("i");
    mark.style.cssText = "display:inline-block;width:0;height:0";
    span.append(mark);
    element.replaceChildren(span);
    return () => mark.getBoundingClientRect().bottom;
  };
  const title = baseline(document.querySelector(".app-header h1"));
  const links = [...document.querySelectorAll(".header-link")].map((link) => ({ Text: link.textContent, read: baseline(link) }));
  await settle();
  return {
    Title: title(), Links: links.map((link) => ({ Text: link.Text, Baseline: link.read() })),
    ...heights, Sideways: sideways(), Errors: window.__errors,
  };
})()
`

func TestBrowserHeaderLinksStandOnTheTitlesBaseline(t *testing.T) {
	t.Parallel()
	for _, size := range headerBaselineSizes {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			t.Parallel()
			handler := listHandler(t, func(context.Context) ([]core.Task, error) { return nil, nil })
			var reading headerBaselineReading
			openInBrowser(t, handler, browserPage{
				Width: size.width, Height: size.height, Phone: size.phone, Path: "/",
				BeforeLoad: phoneWatch, Script: headerBaselineScript,
			}, &reading)
			if len(reading.Errors) > 0 {
				t.Fatalf("the page threw %v", reading.Errors)
			}
			if reading.Sideways > 0 {
				t.Errorf("the page scrolls sideways by %.1fpx", reading.Sideways)
			}
			if len(reading.Links) == 0 {
				t.Fatal("the header draws no route link")
			}
			for _, link := range reading.Links {
				if off := link.Baseline - reading.Title; math.Abs(off) > 0.5 {
					t.Errorf("%q stands %.1fpx below the title's baseline", link.Text, off)
				}
			}
			// The links do not make the row taller than the title block, even
			// as a phone's 44px targets. Workbench also puts the eyebrow on
			// its sidebar wordmark's line by this height (see chrome.css).
			if math.Abs(reading.Lead-reading.TitleBlock) > 0.5 {
				t.Errorf("the title row is %.1fpx tall, and the eyebrow and title alone are %.1fpx", reading.Lead, reading.TitleBlock)
			}
		})
	}
}
