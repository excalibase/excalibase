// Package creditmeter samples what an org reserves every five minutes and
// bills it to the org's credit once an hour (EXC-866).
package creditmeter

import (
	"math/big"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credits"
)

const (
	// SlotLength is how often usage is sampled; an hour holds SlotsPerHour slots.
	SlotLength   = 5 * time.Minute
	SlotsPerHour = int64(time.Hour / SlotLength)
	// HoursPerMonth turns a monthly price into an hourly one, as AWS and Railway do.
	HoursPerMonth = 730
)

// Rates are what a month of each resource costs, in micro-dollars.
type Rates struct {
	VCPUMonth    credits.Micros
	RAMGiBMonth  credits.Micros
	DiskGiBMonth credits.Micros
}

// Prices are the rates of each kind of service. They are configuration; Version is
// written on every charge so a price change is traceable.
type Prices struct {
	Version   string
	Container Rates
	Database  Rates
}

// Tier is the price list a service is charged on.
type Tier int

const (
	// TierDatabase is every managed database (Postgres, MySQL, DocumentDB and any database kind).
	TierDatabase Tier = iota
	// TierContainer is every container that is not a database: apps and the functions runtime.
	TierContainer
)

// TierOf is the price list of a service kind. A kind this list does not know is charged as a
// database, the dearer tier, so a new kind is never billed below what it may cost until it is added here.
func TierOf(serviceKind string) Tier {
	switch serviceKind {
	case "app", "functions":
		return TierContainer
	default:
		return TierDatabase
	}
}

// RatesFor is the rates a service of the tier is charged at.
func (p Prices) RatesFor(tier Tier) Rates {
	if tier == TierContainer {
		return p.Container
	}
	return p.Database
}

// Amounts is a CPU, memory and disk reservation.
type Amounts struct {
	CPUMilli    int64
	MemoryBytes int64
	DiskBytes   int64
}

// Slot is what an org reserved at one sample, with the allowance of the plan it
// was on then, so a later plan change never reprices an hour already sampled.
type Slot struct {
	CPUMilli    int64
	MemoryBytes int64
	DiskBytes   int64
	// Container and Database are what each kind of service reserves, each the largest of its slot. A slot
	// with neither (sampled before the split) is billed as all databases.
	Container Amounts
	Database  Amounts
	Allowance Allowance
}

// Allowance is the part of a plan that is never charged, subtracted from every slot.
type Allowance struct {
	CPUMilli    int64
	MemoryBytes int64
	DiskBytes   int64
}

const bytesPerGiB = int64(1) << 30

// Usage is an hour's reservation above the allowance, summed over its slots.
type Usage struct {
	// The totals over both kinds, for the ledger entry's details.
	CPUMilliSlots   int64
	MemoryByteSlots int64
	DiskByteSlots   int64
	// Container and Database are the same usage split by the kind of service, each at its own rates.
	Container Amounts
	Database  Amounts
}

// SumOver adds up, slot by slot, what is reserved above the allowance the slot was sampled under. A slot
// below its allowance in one dimension never offsets another dimension or slot. The allowance goes to the
// databases first (the dearer kind, and what a free plan's allowance is for), what is left to containers.
func SumOver(slots []Slot) Usage {
	var used Usage
	for _, slot := range slots {
		slot = slot.split()
		database := slot.Database
		var spare Allowance
		spare.CPUMilli, database.CPUMilli = allowed(database.CPUMilli, slot.Allowance.CPUMilli)
		spare.MemoryBytes, database.MemoryBytes = allowed(database.MemoryBytes, slot.Allowance.MemoryBytes)
		spare.DiskBytes, database.DiskBytes = allowed(database.DiskBytes, slot.Allowance.DiskBytes)
		used.Database = used.Database.Plus(database)
		used.Container = used.Container.Plus(Amounts{
			CPUMilli:    over(slot.Container.CPUMilli, spare.CPUMilli),
			MemoryBytes: over(slot.Container.MemoryBytes, spare.MemoryBytes),
			DiskBytes:   over(slot.Container.DiskBytes, spare.DiskBytes),
		})
	}
	used.CPUMilliSlots = used.Container.CPUMilli + used.Database.CPUMilli
	used.MemoryByteSlots = used.Container.MemoryBytes + used.Database.MemoryBytes
	used.DiskByteSlots = used.Container.DiskBytes + used.Database.DiskBytes
	return used
}

// split gives a slot sampled before containers and databases were told apart all its totals as databases.
func (s Slot) split() Slot {
	if s.Container == (Amounts{}) && s.Database == (Amounts{}) {
		s.Database = Amounts{CPUMilli: s.CPUMilli, MemoryBytes: s.MemoryBytes, DiskBytes: s.DiskBytes}
	}
	return s
}

// Plus adds two reservations.
func (a Amounts) Plus(b Amounts) Amounts {
	return Amounts{CPUMilli: a.CPUMilli + b.CPUMilli, MemoryBytes: a.MemoryBytes + b.MemoryBytes, DiskBytes: a.DiskBytes + b.DiskBytes}
}

// allowed takes reserved from the allowance: what is left of the allowance, and what is still to be charged.
func allowed(reserved, allowance int64) (spare, charged int64) {
	return max(0, allowance-reserved), over(reserved, allowance)
}

// Cost is the usage times each kind's monthly prices, over 730 hours of 12 slots. The
// sum is exact (rational) and rounded half up once, for the whole hour.
func (u Usage) Cost(prices Prices) credits.Micros {
	total := new(big.Rat)
	for tier, amounts := range map[Tier]Amounts{TierContainer: u.Container, TierDatabase: u.Database} {
		rates := prices.RatesFor(tier)
		total.Add(total, share(amounts.CPUMilli, 1000, rates.VCPUMonth))
		total.Add(total, share(amounts.MemoryBytes, bytesPerGiB, rates.RAMGiBMonth))
		total.Add(total, share(amounts.DiskBytes, bytesPerGiB, rates.DiskGiBMonth))
	}
	total.Quo(total, new(big.Rat).SetInt64(HoursPerMonth*SlotsPerHour))
	return roundHalfUp(total)
}

// HourCost is what the slots of one hour cost. A slot that was not sampled bills nothing.
func HourCost(slots []Slot, prices Prices) credits.Micros {
	return SumOver(slots).Cost(prices)
}

func over(reserved, allowed int64) int64 { return max(0, reserved-allowed) }

// share is amount/unit of a monthly price, exactly.
func share(amount, unit int64, monthly credits.Micros) *big.Rat {
	return new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(amount), big.NewInt(int64(monthly))), big.NewInt(unit))
}

func roundHalfUp(value *big.Rat) credits.Micros {
	doubled := new(big.Int).Mul(value.Num(), big.NewInt(2))
	denominator := new(big.Int).Mul(value.Denom(), big.NewInt(2))
	doubled.Add(doubled, value.Denom())
	return credits.Micros(doubled.Div(doubled, denominator).Int64())
}
