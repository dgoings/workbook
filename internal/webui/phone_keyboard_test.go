package webui

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// An on-screen keyboard opening while a field has focus. The phone layout is
// chosen by the window's size: 560px wide or less, or a touch screen 500px
// tall or less. A keyboard that shrank the window would change the second
// half of that mid-typing, so the page declares that a keyboard covers it
// instead (interactive-widget=resizes-visual in head.html), which is also
// what every current phone browser does by default.
//
// These shrink the window as a browser that does hand the keyboard's height
// out of the layout would, and say what then happens: a phone, upright or
// sideways, keeps its layout, since a keyboard only ever makes the window
// shorter; a tablet held sideways is the one screen that can cross from the
// desktop layout to the phone's, and where it does, the reader's typing
// survives — the field keeps its focus and its text and takes the next
// letter.

type phoneKeyboardReading struct {
	Unfinished  string
	PhoneBefore bool
	PhoneAfter  bool
	Focused     bool
	Value       string
	Errors      []string
}

const phoneKeyboardScript = phoneHelpers + `
(async () => {
  const reading = {};
  try {
    await waitFor(() => document.querySelector(".task-card .task-id-copy") && document.querySelector("[data-updated-text]").textContent !== "Loaded from this checkout", "the board to load");
    await settle();
    const phone = () => getComputedStyle(document.querySelector("[data-status-tabs]")).display !== "none";
    reading.PhoneBefore = phone();
    const field = document.querySelector("[data-filter-q]");
    await tap(field);
    await type("que");
    await settle();
    await touchInput({ viewport: KEYBOARD });
    await waitFor(() => innerHeight === KEYBOARD.height, "the window to shrink");
    await pause(200);
    await settle();
    reading.PhoneAfter = phone();
    await type("ued");
    await settle();
    reading.Focused = document.activeElement === field;
    reading.Value = field.value;
  } catch (error) {
    reading.Unfinished = String(error && error.stack || error);
  }
  reading.Errors = window.__errors;
  return reading;
})()
`

func TestBrowserPhoneKeyboardKeepsTheLayoutWhileTyping(t *testing.T) {
	t.Parallel()
	for _, screen := range []struct {
		name                  string
		width, height, keyTop int
		phone, flips          bool
	}{
		{"phone upright", 390, 844, 420, true, false},
		{"phone sideways", 844, 390, 180, true, false},
		{"small phone sideways", 667, 375, 170, true, false},
		{"tablet sideways", 1280, 800, 400, false, true},
	} {
		t.Run(screen.name, func(t *testing.T) {
			t.Parallel()
			var reading phoneKeyboardReading
			script := strings.ReplaceAll(phoneKeyboardScript, "KEYBOARD", fmt.Sprintf("({ width: %d, height: %d })", screen.width, screen.keyTop))
			openInBrowser(t, newPhoneBoard().handler(t), browserPage{
				Width: screen.width, Height: screen.height, Phone: true, Path: "/",
				BeforeLoad: phoneWatch, Script: script,
			}, &reading)
			if reading.Unfinished != "" {
				t.Fatalf("the reader could not finish: %s", reading.Unfinished)
			}
			if reading.PhoneBefore != screen.phone {
				t.Errorf("at %dx%d the board is laid out for a phone: %v, want %v", screen.width, screen.height, reading.PhoneBefore, screen.phone)
			}
			if want := screen.phone != screen.flips; reading.PhoneAfter != want {
				t.Errorf("with %dpx left above the keyboard the board is laid out for a phone: %v, want %v", screen.keyTop, reading.PhoneAfter, want)
			}
			if !reading.Focused || reading.Value != "queued" {
				t.Errorf("after the keyboard opened the field has focus: %v and holds %q, want focus and %q", reading.Focused, reading.Value, "queued")
			}
			if len(reading.Errors) > 0 {
				t.Errorf("the page threw %v", reading.Errors)
			}
		})
	}
}

// The page tells the browser an on-screen keyboard covers it rather than
// shrinking it, so the layout chosen by the window's height does not change
// under a reader typing.
func TestHandlerDeclaresTheKeyboardCoversThePage(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	newPhoneBoard().handler(t).ServeHTTP(response, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(response.Body.String(), `<meta name="viewport" content="width=device-width, initial-scale=1, interactive-widget=resizes-visual">`) {
		t.Errorf("the board's viewport does not declare interactive-widget=resizes-visual")
	}
}
