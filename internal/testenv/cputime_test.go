package testenv

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProcessCPUTimeCountsWork(t *testing.T) {
	t.Parallel()
	before := ProcessCPUTime(t)
	sum := 0
	for index := 0; index < 200_000_000; index++ {
		sum += index & 3
	}
	if sum == 0 {
		t.Fatal("the loop did nothing")
	}
	if after := ProcessCPUTime(t); after <= before {
		t.Fatalf("ProcessCPUTime() went from %s to %s across a busy loop", before, after)
	}
}

// Mutation witness: returning the zero reading instead of failing makes both
// ends of a measurement zero, so every "took under N seconds" assertion passes.
func TestProcessCPUTimeFailsTheTestWhenTheReadingFails(t *testing.T) {
	t.Parallel()
	recorder := &outcomeRecorder{TB: t}

	processCPUTimeFrom(recorder, func() (time.Duration, error) {
		return 0, errors.New("getrusage: operation not permitted")
	})

	if !recorder.fataled {
		t.Fatal("a failed reading did not fail the test")
	}
	if !strings.Contains(recorder.fatal, "getrusage: operation not permitted") {
		t.Fatalf("failure message %q does not carry the error", recorder.fatal)
	}
	if !recorder.helper {
		t.Fatal("the failure is not attributed to the caller")
	}
}

func TestProcessCPUTimeReturnsTheReading(t *testing.T) {
	t.Parallel()
	recorder := &outcomeRecorder{TB: t}

	got := processCPUTimeFrom(recorder, func() (time.Duration, error) { return 3 * time.Second, nil })

	if recorder.fataled {
		t.Fatalf("a good reading failed the test: %q", recorder.fatal)
	}
	if got != 3*time.Second {
		t.Fatalf("reading = %s, want 3s", got)
	}
}
