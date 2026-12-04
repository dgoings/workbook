package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/dgoings/workbook/internal/core"
)

// compactRelicDocument reads input through readCompactRelicDocument with the
// given limits and fails the test on a read error.
func compactRelicDocument(t *testing.T, input []byte, limit, rawLimit int64) ([]byte, relicDocumentSize) {
	t.Helper()
	content, size, err := readCompactRelicDocument(bytes.NewReader(input), limit, rawLimit)
	if err != nil {
		t.Fatalf("readCompactRelicDocument(%q): %v", input, err)
	}
	return content, size
}

// The reader keeps what json.Compact keeps: every byte of every string, and
// none of the white space between values.
func TestReadCompactRelicDocumentDropsOnlyWhiteSpaceBetweenValues(t *testing.T) {
	t.Parallel()
	for _, input := range []string{
		"{\n  \"format\": \"workbook.relic\",\n\t\"parts\": [ 1 , 2.5e3, true, false, null ]\r\n}\n",
		`{ "text" : "  two spaces, a tab\there and a line\nbreak  " }`,
		`[ "a quote \" then  spaces", "a backslash \\", "\\\" ", "\\\\  ", " \\\\\" x " ]`,
		`{"\"key  with space\"" : "  "}`,
		`"  a top-level string  "`,
		`  [  ]  `,
		"{\"t\":\"\\u0020 \\n \\\\n\"}",
	} {
		content, size := compactRelicDocument(t, []byte(input), 1<<20, 1<<20)
		if size != relicDocumentFits {
			t.Fatalf("%q: size = %v, want it to fit", input, size)
		}
		var want bytes.Buffer
		if err := json.Compact(&want, []byte(input)); err != nil {
			t.Fatalf("%q is not valid JSON: %v", input, err)
		}
		if !bytes.Equal(content, want.Bytes()) {
			t.Errorf("%q read as %q, want %q", input, content, want.Bytes())
		}
	}
}

// Input that is not valid JSON stays invalid, so the checks after the read
// refuse it as before: white space between two bare words is kept as one
// space, and everything inside an unclosed string is kept.
func TestReadCompactRelicDocumentKeepsInvalidJSONInvalid(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ input, want string }{
		{"[1 2]", "[1 2]"},
		{"[1 \n\t 2]", "[1 2]"},
		{"{\"a\": tru e}", `{"a":tru e}`},
		{"[- 1]", "[- 1]"},
		{"[1. 5]", "[1. 5]"},
		{`["a" "b"]`, `["a""b"]`},
		{`{"a" : 1 , }`, `{"a":1,}`},
		{"\"open  string \\\"  ", "\"open  string \\\"  "},
		{"{} {}", "{}{}"},
		{"1 2", "1 2"},
		{"\xff \xfe", "\xff \xfe"},
	} {
		content, size := compactRelicDocument(t, []byte(test.input), 1<<20, 1<<20)
		if size != relicDocumentFits || string(content) != test.want {
			t.Errorf("%q read as (%q, %v), want %q", test.input, content, size, test.want)
		}
		if json.Valid(content) != json.Valid([]byte(test.input)) {
			t.Errorf("%q: valid JSON %v before the read and %v after it", test.input, json.Valid([]byte(test.input)), json.Valid(content))
		}
	}
}

// The limit counts the bytes kept; the raw limit counts every byte read.
func TestReadCompactRelicDocumentLimits(t *testing.T) {
	t.Parallel()
	value := `["abc", "d e"]` // 13 bytes kept
	indented := "\n\n" + strings.ReplaceAll(value, ",", ",\n          ") + "\n\n"
	for _, test := range []struct {
		name            string
		input           string
		limit, rawLimit int64
		want            relicDocumentSize
	}{
		{"compact, at the limit", value, 13, 100, relicDocumentFits},
		{"compact, one byte over", value, 12, 100, relicDocumentOverLimit},
		{"indented, over the limit raw and at it compact", indented, 13, 100, relicDocumentFits},
		{"indented, one byte over compact", indented, 12, 100, relicDocumentOverLimit},
		{"at the raw limit", indented, 13, int64(len(indented)), relicDocumentFits},
		{"one byte over the raw limit", indented, 13, int64(len(indented)) - 1, relicDocumentOverRawLimit},
		{"white space inside a string counts", `"` + strings.Repeat(" ", 20) + `"`, 21, 100, relicDocumentOverLimit},
	} {
		content, size := compactRelicDocument(t, []byte(test.input), test.limit, test.rawLimit)
		if size != test.want {
			t.Errorf("%s: size = %v, want %v", test.name, size, test.want)
		}
		if size == relicDocumentFits && string(content) != `["abc","d e"]` {
			t.Errorf("%s: content = %q", test.name, content)
		}
		if int64(len(content)) > test.limit+1 {
			t.Errorf("%s: %d bytes kept, more than one past the limit of %d", test.name, len(content), test.limit)
		}
	}
}

// endlessReader repeats pattern for ever, counting what was taken from it, and
// fails once more than bound bytes were taken, so a reader with no bound fails
// the test instead of running for ever.
type endlessReader struct {
	pattern []byte
	offset  int
	taken   int64
	bound   int64
}

func (reader *endlessReader) Read(buffer []byte) (int, error) {
	if reader.taken > reader.bound {
		return 0, errors.New("the input was read past any bound")
	}
	for written := 0; written < len(buffer); {
		count := copy(buffer[written:], reader.pattern[reader.offset:])
		written += count
		reader.offset = (reader.offset + count) % len(reader.pattern)
	}
	reader.taken += int64(len(buffer))
	return len(buffer), nil
}

// Input that never ends is cut off whether it is content, which fills the
// limit, or white space, which keeps nothing and so meets the raw limit.
func TestReadCompactRelicDocumentCutsOffEndlessInput(t *testing.T) {
	t.Parallel()
	const limit, rawLimit = 1 << 16, 1 << 20
	for _, test := range []struct {
		name    string
		pattern string
		want    relicDocumentSize
	}{
		{"endless content", "[1,", relicDocumentOverLimit},
		{"endless white space", " \t\r\n", relicDocumentOverRawLimit},
		{"endless white space in a string", `"  `, relicDocumentOverLimit},
	} {
		input := &endlessReader{pattern: []byte(test.pattern), bound: rawLimit + 1<<20}
		content, size, err := readCompactRelicDocument(input, limit, rawLimit)
		if err != nil || size != test.want {
			t.Fatalf("%s: (size %v, %v), want size %v", test.name, size, err, test.want)
		}
		if int64(len(content)) > limit+1 {
			t.Fatalf("%s: %d bytes kept, more than one past the limit", test.name, len(content))
		}
		if input.taken > rawLimit+1 {
			t.Fatalf("%s: %d bytes were read, more than one past the raw limit", test.name, input.taken)
		}
	}
}

// A read error is returned as it was.
func TestReadCompactRelicDocumentReturnsReadErrors(t *testing.T) {
	t.Parallel()
	failure := errors.New("disk on fire")
	_, _, err := readCompactRelicDocument(io.MultiReader(strings.NewReader("{ "), &failingReader{failure}), 100, 100)
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v, want %v", err, failure)
	}
}

type failingReader struct{ err error }

func (reader *failingReader) Read([]byte) (int, error) { return 0, reader.err }

// The raw limit is a fixed multiple of the limit.
func TestRelicDocumentRawLimit(t *testing.T) {
	t.Parallel()
	if maxRelicDocumentRawBytes != 32*maxRelicDocumentBytes {
		t.Fatalf("maxRelicDocumentRawBytes = %d, want 32 times %d", maxRelicDocumentRawBytes, maxRelicDocumentBytes)
	}
}

// A relic whose fields nest deeply exports, indented, to far more than the
// limit; the export is read without its white space, so it imports again as
// the same relic. This creates a 2 MiB relic and moves a 70 MiB export through
// --from-file.
func TestRelicExportOverTheLimitImportsAgain(t *testing.T) {
	t.Parallel()
	repository := initializedRepository(t)
	// 30 levels of lists around 7,000 ones: 14 KiB stored, and every one is
	// a line of its own, 70 spaces deep, in the export.
	nested := strings.Repeat("[", 30) + strings.TrimSuffix(strings.Repeat("1,", 7000), ",") + strings.Repeat("]", 30)
	var document strings.Builder
	document.WriteString(`{"format":"workbook.relic","version":1,"title":"Deep fields","type":"paper","schema":null,"properties":{},"parts":[`)
	for index := 0; index < 140; index++ {
		if index > 0 {
			document.WriteString(",")
		}
		fmt.Fprintf(&document, `{"type":"table","fields":{"cells":%s},"body":{"format":"txt","text":"  part %d \" \\ "}}`, nested, index)
	}
	document.WriteString(`],"links":[]}`)
	created := mustCreateRelic(t, repository, "--from-file", writeRelicDocumentFile(t, []byte(document.String())))

	exported := exportRelic(t, repository, created.Relic.ID)
	if len(exported) <= maxRelicDocumentBytes {
		t.Fatalf("the export is %d bytes, want it over the %d byte limit", len(exported), maxRelicDocumentBytes)
	}
	want, err := core.DecodeRelicDocument(exported)
	if err != nil {
		t.Fatalf("DecodeRelicDocument(export): %v", err)
	}
	for _, source := range []string{"file", "standard input"} {
		var copied core.RelicMutationResult
		if source == "file" {
			copied = mustCreateRelic(t, repository, "--from-file", writeRelicDocumentFile(t, exported))
		} else {
			copied = mustCreateRelicWithInput(t, repository, string(exported), "--from-file", "-")
		}
		got, err := core.DecodeRelicDocument(exportRelic(t, repository, copied.Relic.ID))
		if err != nil {
			t.Fatalf("%s: DecodeRelicDocument(second export): %v", source, err)
		}
		assertSameRelicContent(t, want, got)
		if text := *got.Parts[3].Body.Text; text != `  part 3 " \ ` {
			t.Fatalf("%s: a body's text read back as %q", source, text)
		}
	}
}
