package creditmeter

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

const gib = int64(1) << 30

// planPrices are the v2 defaults: containers $7.30 / $2.90 / $0.05, databases $12.20 / $4.90 / $0.08.
var planPrices = Prices{
	Version:   "v2",
	Container: Rates{VCPUMonth: 7_300_000, RAMGiBMonth: 2_900_000, DiskGiBMonth: 50_000},
	Database:  Rates{VCPUMonth: 12_200_000, RAMGiBMonth: 4_900_000, DiskGiBMonth: 80_000},
}

// asContainer marks the whole reservation of a slot as containers'.
func asContainer(slot Slot) Slot {
	slot.Container = Amounts{CPUMilli: slot.CPUMilli, MemoryBytes: slot.MemoryBytes, DiskBytes: slot.DiskBytes}
	return slot
}

func slots(n int, slot Slot) []Slot {
	out := make([]Slot, n)
	for i := range out {
		out[i] = slot
	}
	return out
}

func TestAQuarterVCPUForAnHourIsThePlansGoldenFigure(t *testing.T) {
	// 12,200,000 x 0.25 x 12 / (730 x 12) = 4178.08, rounded half up once.
	got := HourCost(slots(12, Slot{CPUMilli: 250}), planPrices)
	if got != 4178 {
		t.Fatalf("a quarter vCPU for one hour: want 4178 micros, got %d", got)
	}
}

func TestRoundingHappensOnceForTheHourNotPerSlot(t *testing.T) {
	// One slot is 348.17 micros: rounding each slot would give 12 x 348 = 4176, not 4178.
	perSlot := HourCost(slots(1, Slot{CPUMilli: 250}), planPrices)
	if perSlot != 348 {
		t.Fatalf("one slot: want 348, got %d", perSlot)
	}
	if got := HourCost(slots(12, Slot{CPUMilli: 250}), planPrices); got != 4178 {
		t.Fatalf("an hour must round once: want 4178, got %d", got)
	}
}

func TestAHalfMicroRoundsUp(t *testing.T) {
	// 1 vCPU for 12 slots costs price x 12 / 8760 = price / 730; a price of 365 is exactly 0.5.
	prices := Prices{Version: "v", Database: Rates{VCPUMonth: 365}}
	if got := HourCost(slots(12, Slot{CPUMilli: 1000}), prices); got != 1 {
		t.Fatalf("0.5 micro must round up to 1, got %d", got)
	}
}

func TestOnlyTheSlotsPresentAreBilled(t *testing.T) {
	got := HourCost(slots(6, Slot{CPUMilli: 250}), planPrices)
	if got != 2089 {
		t.Fatalf("half the slots bill half: want 2089 (2089.04), got %d", got)
	}
}

// within gives a slot the allowance it was sampled under.
func within(slot Slot, allowance Allowance) Slot {
	slot.Allowance = allowance
	return slot
}

func TestTheAllowanceIsSubtractedPerSlotAndPerDimension(t *testing.T) {
	allowance := Allowance{CPUMilli: 1000, MemoryBytes: gib, DiskBytes: 10 * gib}
	inside := within(Slot{CPUMilli: 1000, MemoryBytes: gib, DiskBytes: 10 * gib}, allowance)
	if got := HourCost(slots(12, inside), planPrices); got != 0 {
		t.Fatalf("usage inside the allowance is free, got %d", got)
	}
	// 0.5 vCPU, 1 GiB RAM and 5 GiB disk over the allowance for the whole hour:
	// (0.5x12.2 + 1x4.9 + 5x0.08) = 11.4 dollars a month -> 11,400,000 / 730 = 15616.44
	over := within(Slot{CPUMilli: 1500, MemoryBytes: 2 * gib, DiskBytes: 15 * gib}, allowance)
	if got := HourCost(slots(12, over), planPrices); got != 15616 {
		t.Fatalf("over the allowance: want 15616, got %d", got)
	}
}

func TestADimensionBelowItsAllowanceNeverOffsetsAnother(t *testing.T) {
	allowance := Allowance{CPUMilli: 1000, MemoryBytes: gib, DiskBytes: 10 * gib}
	// CPU is 800 under; disk is 1 GiB over: only the disk bills.
	slot := within(Slot{CPUMilli: 200, MemoryBytes: 0, DiskBytes: 11 * gib}, allowance)
	got := HourCost(slots(12, slot), planPrices)
	want := HourCost(slots(12, Slot{DiskBytes: gib}), planPrices)
	if got != want || got == 0 {
		t.Fatalf("only the 1 GiB of disk bills: want %d, got %d", want, got)
	}
}

func TestAllowanceIsPerSlotSoABusySlotDoesNotBorrowFromAnIdleOne(t *testing.T) {
	allowance := Allowance{CPUMilli: 1000}
	mixed := append(slots(6, within(Slot{CPUMilli: 2000}, allowance)), slots(6, within(Slot{}, allowance))...)
	steady := slots(12, within(Slot{CPUMilli: 1000}, allowance))
	if HourCost(mixed, planPrices) == 0 {
		t.Fatal("six slots at 2 vCPU are billed for their extra vCPU even when the other six are idle")
	}
	if HourCost(steady, planPrices) != 0 {
		t.Fatal("a steady 1 vCPU is inside the allowance")
	}
}

func TestEachSlotKeepsTheAllowanceItWasSampledUnder(t *testing.T) {
	// The org was on a plan with a 1 vCPU allowance for the first half hour and on one with none after.
	onFree := slots(6, within(Slot{CPUMilli: 1000}, Allowance{CPUMilli: 1000}))
	onPaid := slots(6, Slot{CPUMilli: 1000})
	got := HourCost(append(onFree, onPaid...), planPrices)
	want := HourCost(slots(6, Slot{CPUMilli: 1000}), planPrices)
	if got != want || got == 0 {
		t.Fatalf("only the six slots sampled with no allowance bill: want %d, got %d", want, got)
	}
}

func TestLargeSizesDoNotOverflow(t *testing.T) {
	huge := Slot{CPUMilli: 1_000_000, MemoryBytes: 1 << 50, DiskBytes: 1 << 50}
	if got := HourCost(slots(12, huge), planPrices); got <= 0 {
		t.Fatalf("a huge reservation must cost a positive amount, got %d", got)
	}
}

func TestNoSlotsCostNothing(t *testing.T) {
	if got := HourCost(nil, planPrices); got != 0 {
		t.Fatalf("no samples, no bill: got %d", got)
	}
}

// month is 730 hours, so an hour of one vCPU costs the monthly price / 730.
func TestContainersAndDatabasesAreChargedAtTheirOwnRates(t *testing.T) {
	for name, c := range map[string]struct {
		slot Slot
		want credits.Micros
	}{
		"a vCPU of database":      {Slot{CPUMilli: 1000}, 16712},               // 12.20 / 730
		"a vCPU of container":     {asContainer(Slot{CPUMilli: 1000}), 10000},  // 7.30 / 730
		"a GiB of database RAM":   {Slot{MemoryBytes: gib}, 6712},              // 4.90 / 730
		"a GiB of container RAM":  {asContainer(Slot{MemoryBytes: gib}), 3973}, // 2.90 / 730
		"a GiB of database disk":  {Slot{DiskBytes: gib}, 110},                 // 0.08 / 730
		"a GiB of container disk": {asContainer(Slot{DiskBytes: gib}), 68},     // 0.05 / 730
	} {
		if got := HourCost(slots(12, c.slot), planPrices); got != c.want {
			t.Errorf("%s for an hour: want %d, got %d", name, c.want, got)
		}
	}
}

func TestAHostOfBothKindsIsChargedForEachAtItsRate(t *testing.T) {
	// 1 vCPU of containers inside 3 vCPUs reserved in total: 2 vCPUs are databases.
	mixed := Slot{CPUMilli: 3000, Container: Amounts{CPUMilli: 1000}, Database: Amounts{CPUMilli: 2000}}
	want := HourCost(slots(12, Slot{CPUMilli: 2000}), planPrices) + HourCost(slots(12, asContainer(Slot{CPUMilli: 1000})), planPrices)
	if got := HourCost(slots(12, mixed), planPrices); got != want {
		t.Fatalf("want %d, got %d", want, got)
	}
}

func TestTheAllowanceGoesToDatabasesFirstThenContainers(t *testing.T) {
	allowance := Allowance{CPUMilli: 1000}
	// 0.5 vCPU of database and 1 vCPU of container: the allowance covers the database and 0.5 vCPU of the container.
	slot := within(Slot{CPUMilli: 1500, Container: Amounts{CPUMilli: 1000}, Database: Amounts{CPUMilli: 500}}, allowance)
	want := HourCost(slots(12, asContainer(Slot{CPUMilli: 500})), planPrices)
	if got := HourCost(slots(12, slot), planPrices); got != want {
		t.Fatalf("only 0.5 vCPU of container bills: want %d, got %d", want, got)
	}
	// With no database the whole allowance covers containers.
	if got := HourCost(slots(12, within(asContainer(Slot{CPUMilli: 1000}), allowance)), planPrices); got != 0 {
		t.Fatalf("containers inside the allowance are free, got %d", got)
	}
}

func TestTierOfPutsEveryKindOnItsPriceList(t *testing.T) {
	for kind, want := range map[string]Tier{
		"app": TierContainer, "functions": TierContainer,
		"database":      TierDatabase,
		"something-new": TierDatabase, // an unknown kind is never billed below the dearer tier
		"":              TierDatabase,
	} {
		if got := TierOf(kind); got != want {
			t.Errorf("TierOf(%q) = %d, want %d", kind, got, want)
		}
	}
}

func TestRatesForReturnsTheRatesOfTheTier(t *testing.T) {
	if planPrices.RatesFor(TierContainer) != planPrices.Container || planPrices.RatesFor(TierDatabase) != planPrices.Database {
		t.Fatal("each tier reads its own rates")
	}
}

func TestADatabaseShareIsBilledEvenWhenAnotherSampleHadMoreContainers(t *testing.T) {
	// The slot kept the largest of each kind: 2 vCPU of database from one sample, 3 vCPU of containers from another.
	// Totals alone (3000) would have left the database share at 0.
	slot := Slot{CPUMilli: 3000, Container: Amounts{CPUMilli: 3000}, Database: Amounts{CPUMilli: 2000}}
	want := HourCost(slots(12, Slot{Database: Amounts{CPUMilli: 2000}}), planPrices) + HourCost(slots(12, asContainer(Slot{CPUMilli: 3000})), planPrices)
	got := HourCost(slots(12, slot), planPrices)
	if got != want || SumOver(slots(1, slot)).Database.CPUMilli != 2000 {
		t.Fatalf("the database's 2 vCPU bill at the database rate: want %d, got %d", want, got)
	}
}

func TestASlotWithNoSplitIsBilledAsAllDatabases(t *testing.T) {
	used := SumOver(slots(1, Slot{CPUMilli: 1000, MemoryBytes: gib, DiskBytes: gib}))
	if used.Container != (Amounts{}) || used.Database != (Amounts{CPUMilli: 1000, MemoryBytes: gib, DiskBytes: gib}) {
		t.Fatalf("a slot sampled before the split is all databases: %+v", used)
	}
}
