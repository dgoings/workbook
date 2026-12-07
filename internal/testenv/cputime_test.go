package testenv

import "testing"

func TestProcessCPUTimeCountsWork(t *testing.T) {
	before := ProcessCPUTime()
	sum := 0
	for index := 0; index < 200_000_000; index++ {
		sum += index & 3
	}
	if sum == 0 {
		t.Fatal("the loop did nothing")
	}
	if after := ProcessCPUTime(); after <= before {
		t.Fatalf("ProcessCPUTime() went from %s to %s across a busy loop", before, after)
	}
}
