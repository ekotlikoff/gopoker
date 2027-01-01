package model

import "testing"

func TestPlanChipStacksTableScaledDenominations(t *testing.T) {
	// User's example: $400 total at table, $200 all-in must NOT use $100 (black) chips
	// and should produce multiple physical stacks of smaller denominations.
	stacks := PlanChipStacks(200, 400)
	if len(stacks) < 2 {
		t.Fatalf("expected multi-stack visual for $200 all-in on $400 table, got %d stacks: %v", len(stacks), stacks)
	}
	total := 0
	for _, s := range stacks {
		total += len(s)
		for _, color := range s {
			if color == "black" || color == "blue" || color == "yellow" || color == "brown" {
				t.Fatalf("unexpected oversized chip %q for $400 table: %v", color, stacks)
			}
		}
	}
	if total < 12 {
		t.Fatalf("expected rich stack (>=12 chips) for $200 all-in on $400 table, got %d: %v", total, stacks)
	}

	// Small blind ($10) on a $400 table should stay compact (1 stack of 2 red $5 chips).
	small := PlanChipStacks(10, 400)
	if len(small) != 1 || len(small[0]) != 2 || small[0][0] != "red" {
		t.Fatalf("expected compact 2x red stack for $10 on $400 table, got %v", small)
	}

	// Default $4,000 table (2x $2,000): $2,000 all-in should use $100 (black) chips across 3 stacks,
	// NOT just 2 yellow $1,000 chips.
	defaultAllIn := PlanChipStacks(2000, 4000)
	if len(defaultAllIn) != 3 {
		t.Fatalf("expected 3 stacks for $2000 all-in on $4000 table, got %d: %v", len(defaultAllIn), defaultAllIn)
	}
	for _, s := range defaultAllIn {
		for _, color := range s {
			if color == "yellow" || color == "blue" || color == "brown" {
				t.Fatalf("unexpected oversized chip %q on $4000 table: %v", color, defaultAllIn)
			}
		}
	}
}
