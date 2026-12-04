package memorybudget

import (
	"runtime/debug"
	"testing"
)

func TestDeriveKeepsThePlanInsideTheMeasuredModel(t *testing.T) {
	// The capacities are the shipped default (2 GiB), the deployment that was
	// killed at 14 GiB of resident memory (8 GB), and a capacity small enough
	// that the fixed overhead and the staging floor dominate it.
	for _, capacity := range []int64{1 << 20, 2 << 30, 8_000_000_000} {
		plan := Derive(capacity)
		if plan.CacheHighWaterBytes != capacity/8*7 && plan.CacheHighWaterBytes != capacity*7/8 {
			t.Fatalf("capacity %d: payload = %d, want the cache high-water mark", capacity, plan.CacheHighWaterBytes)
		}
		if plan.StagingBytes <= 0 {
			t.Fatalf("capacity %d: staging = %d, want a positive budget", capacity, plan.StagingBytes)
		}
		if plan.StagingBytes > capacity {
			t.Fatalf("capacity %d: staging = %d, want no more than the capacity", capacity, plan.StagingBytes)
		}
		// The limit exists to replace the runtime's doubling with a bounded
		// headroom. Everything above the fixed overhead must stay under twice
		// the payload; the overhead itself is a floor a tiny cache cannot
		// shrink.
		if variable := plan.HeapLimitBytes - fixedOverheadBytes; variable > plan.CacheHighWaterBytes*2+plan.StagingBytes {
			t.Fatalf("capacity %d: variable heap limit = %d, want no more than twice the payload %d plus staging",
				capacity, variable, plan.CacheHighWaterBytes)
		}
		if plan.HeapLimitBytes < plan.CacheHighWaterBytes+plan.StagingBytes {
			t.Fatalf("capacity %d: heap limit = %d, want the payload and staging to fit inside it",
				capacity, plan.HeapLimitBytes)
		}
	}
}

// TestDeriveBoundsARealCacheWellBelowTheDefaultDoubling guards the regression
// that cost 14 GiB of resident memory: neither shipped capacity may plan a heap
// anywhere near twice its own payload.
func TestDeriveBoundsARealCacheWellBelowTheDefaultDoubling(t *testing.T) {
	for _, capacity := range []int64{2 << 30, 8_000_000_000} {
		plan := Derive(capacity)
		if plan.HeapLimitBytes >= plan.CacheHighWaterBytes*2 {
			t.Fatalf("capacity %d: heap limit = %d, want well below twice the payload %d",
				capacity, plan.HeapLimitBytes, plan.CacheHighWaterBytes)
		}
		// The payload's fifth of headroom, plus the staging budget and the
		// fixed overhead, is what the process settles at: 1.28 times the
		// payload for the 8 GB deployment, 1.48 times for the 2 GiB default,
		// against the 2.07 times measured without a limit.
		if got := plan.HeapLimitBytes * 100 / plan.CacheHighWaterBytes; got > 160 {
			t.Fatalf("capacity %d: heap limit is %d%% of the payload, want well under the 207%% of the default doubling", capacity, got)
		}
	}
}

func TestDerivePutsTheLimitAFifthAboveThePayload(t *testing.T) {
	// A fifth of the payload is the headroom the lab confirmed holds a 1.75 GiB
	// payload at 2523 MiB resident, against 3631 MiB without a limit.
	plan := Derive(2 << 30)
	wantHeadroom := plan.CacheHighWaterBytes / 5
	if got := plan.HeapLimitBytes - plan.CacheHighWaterBytes - plan.StagingBytes - fixedOverheadBytes; got != wantHeadroom {
		t.Fatalf("headroom = %d, want %d", got, wantHeadroom)
	}
}

func TestDeriveClampsTheStagingBudget(t *testing.T) {
	if got := Derive(1 << 40).StagingBytes; got != stagingHighBytes {
		t.Fatalf("staging of a huge cache = %d, want the high mark %d", got, stagingHighBytes)
	}
	// A tiny cache still stages a piece as long as the whole capacity.
	if got := Derive(1 << 20).StagingBytes; got != 1<<20 {
		t.Fatalf("staging of a tiny cache = %d, want the capacity", got)
	}
}

func TestPlanOverrunReportsOnlyTheExcess(t *testing.T) {
	plan := Derive(2 << 30)
	if got := plan.Overrun(plan.HeapLimitBytes); got != 0 {
		t.Fatalf("Overrun of an exact fit = %d, want 0", got)
	}
	if got := plan.Overrun(plan.HeapLimitBytes - 1024); got != 1024 {
		t.Fatalf("Overrun = %d, want 1024", got)
	}
	if got := plan.Overrun(0); got != 0 {
		t.Fatalf("Overrun of an unknown availability = %d, want 0", got)
	}
	if got := plan.Overrun(-1); got != 0 {
		t.Fatalf("Overrun of a negative availability = %d, want 0", got)
	}
}

func TestSuggestCapacityNamesACapacityThatFits(t *testing.T) {
	const available = int64(9 << 30)
	suggested := SuggestCapacity(available)
	if suggested <= 0 {
		t.Fatalf("SuggestCapacity(%d) = %d, want a positive capacity", available, suggested)
	}
	if got := Derive(suggested).HeapLimitBytes; got > available {
		t.Fatalf("the suggested capacity %d plans %d bytes, want at most %d", suggested, got, available)
	}
	if got := Derive(suggested + 1).HeapLimitBytes; got <= available {
		t.Fatalf("the next capacity %d plans %d bytes, want more than %d", suggested+1, got, available)
	}
	if got := SuggestCapacity(0); got != 0 {
		t.Fatalf("SuggestCapacity(0) = %d, want 0", got)
	}
}

func TestApplyInstallsTheLimitAndReturnsThePrevious(t *testing.T) {
	plan := Derive(2 << 30)
	previous := plan.Apply()
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	if got := debug.SetMemoryLimit(-1); got != plan.HeapLimitBytes {
		t.Fatalf("installed heap limit = %d, want %d", got, plan.HeapLimitBytes)
	}
}

func TestParseCgroupLimit(t *testing.T) {
	for _, test := range []struct {
		name    string
		content string
		want    int64
		ok      bool
	}{
		{name: "version 2 limit", content: "2147483648\n", want: 2147483648, ok: true},
		{name: "version 2 unlimited", content: "max\n"},
		{name: "empty", content: "  \n"},
		{name: "garbage", content: "twelve\n"},
		{name: "zero", content: "0\n"},
		{name: "version 1 unlimited", content: "9223372036854771712\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := parseCgroupLimit(test.content)
			if ok != test.ok || got != test.want {
				t.Fatalf("parseCgroupLimit(%q) = (%d, %t), want (%d, %t)", test.content, got, ok, test.want, test.ok)
			}
		})
	}
}

func TestParseMeminfoAvailable(t *testing.T) {
	const meminfo = `MemTotal:       16384000 kB
MemFree:          204800 kB
MemAvailable:    9216000 kB
Buffers:               0 kB
`
	got, ok := parseMeminfoAvailable(meminfo)
	if !ok || got != 9216000<<10 {
		t.Fatalf("parseMeminfoAvailable = (%d, %t), want (%d, true)", got, ok, int64(9216000<<10))
	}
	if _, ok := parseMeminfoAvailable("MemTotal: 16384000 kB\n"); ok {
		t.Fatal("parseMeminfoAvailable accepted a meminfo without MemAvailable")
	}
	if _, ok := parseMeminfoAvailable("MemAvailable:\n"); ok {
		t.Fatal("parseMeminfoAvailable accepted a MemAvailable without a value")
	}
}

func TestPickAvailableTakesTheTighterBound(t *testing.T) {
	for _, test := range []struct {
		name     string
		cgroup   int64
		cgroupOK bool
		host     int64
		hostOK   bool
		want     int64
		ok       bool
	}{
		{name: "cgroup is tighter", cgroup: 1 << 30, cgroupOK: true, host: 4 << 30, hostOK: true, want: 1 << 30, ok: true},
		{name: "host is tighter", cgroup: 8 << 30, cgroupOK: true, host: 2 << 30, hostOK: true, want: 2 << 30, ok: true},
		{name: "only cgroup", cgroup: 1 << 30, cgroupOK: true, want: 1 << 30, ok: true},
		{name: "only host", host: 2 << 30, hostOK: true, want: 2 << 30, ok: true},
		{name: "neither"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := pickAvailable(test.cgroup, test.cgroupOK, test.host, test.hostOK)
			if ok != test.ok || got != test.want {
				t.Fatalf("pickAvailable = (%d, %t), want (%d, %t)", got, ok, test.want, test.ok)
			}
		})
	}
}
