package model

import (
	"strings"
	"testing"
)

func TestPlanChipStacksTableScaledDenominations(t *testing.T) {
	// User's example: $400 total at table, $200 all-in must NOT use $100 (black) chips
	// and should produce a rich multi-stack circular/partial-circle pile of smaller chips.
	stacks := PlanChipStacks(200, 400)
	if len(stacks) < 4 {
		t.Fatalf("expected 4+ stacks for $200 all-in on $400 table, got %d stacks: %v", len(stacks), stacks)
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
	if total < 25 {
		t.Fatalf("expected rich stack (>=25 chips) for $200 all-in on $400 table, got %d: %v", total, stacks)
	}

	// Small blind ($10) on a $400 table should stay compact (1 stack of 2 red $5 chips).
	small := PlanChipStacks(10, 400)
	if len(small) != 1 || len(small[0]) != 2 || small[0][0] != "red" {
		t.Fatalf("expected compact 2x red stack for $10 on $400 table, got %v", small)
	}

	// Default $4,000 table (2x $2,000): $2,000 all-in should use $100/$25 chips across 5+ stacks,
	// NOT just 2 yellow $1,000 chips.
	defaultAllIn := PlanChipStacks(2000, 4000)
	if len(defaultAllIn) < 5 {
		t.Fatalf("expected 5+ stacks for $2000 all-in on $4000 table, got %d: %v", len(defaultAllIn), defaultAllIn)
	}
	for _, s := range defaultAllIn {
		for _, color := range s {
			if color == "yellow" || color == "blue" || color == "brown" {
				t.Fatalf("unexpected oversized chip %q on $4000 table: %v", color, defaultAllIn)
			}
		}
	}
}

func TestPlanChipClusterMultiDimensionalShapes(t *testing.T) {
	// Shapes must grow organically with chip count: 1 stack -> multi-row triangle/arc -> full circle (7 stacks).
	cSmall := PlanChipCluster(10, 400)
	cMed := PlanChipCluster(100, 400)
	cBig := PlanChipCluster(200, 400)
	cHuge := PlanChipCluster(400, 400)

	if len(cSmall.Stacks) != 1 {
		t.Fatalf("expected 1 stack for tiny bet, got %d", len(cSmall.Stacks))
	}
	if len(cMed.Stacks) <= len(cSmall.Stacks) {
		t.Fatalf("expected medium bet (%d stacks) to have more stacks than tiny bet (%d)", len(cMed.Stacks), len(cSmall.Stacks))
	}
	if len(cBig.Stacks) <= len(cMed.Stacks) {
		t.Fatalf("expected all-in (%d stacks) to have more stacks than medium bet (%d)", len(cBig.Stacks), len(cMed.Stacks))
	}
	if len(cHuge.Stacks) < 6 {
		t.Fatalf("expected full pot clash to approach circular cluster (6-7 stacks), got %d", len(cHuge.Stacks))
	}

	// Verify multi-dimensional depth: back rows must have higher Y and lower Z than front rows.
	hasBackRow := false
	for _, s := range cBig.Stacks {
		if s.Y >= 10 {
			hasBackRow = true
		}
	}
	if !hasBackRow {
		t.Fatalf("expected multi-dimensional back rows (Y>=10) in big cluster, got %+v", cBig.Stacks)
	}
	if cBig.Width <= 28 || cBig.Height <= 40 {
		t.Fatalf("expected valid cluster bounding box, got %dx%d", cBig.Width, cBig.Height)
	}
}

func TestFormatChipCountsCSV(t *testing.T) {
	csv := FormatChipCountsCSV([]ChipCountCSVRow{
		{Player: "Bob", Status: "seated", Chips: 800, BuyIn: 2000},
		{Player: "Alice", Status: "seated", Chips: 3200, BuyIn: 2000},
		{Player: "=Evil,Player", Status: "standing", Chips: 2000, BuyIn: 4000},
	})
	lines := strings.Split(strings.TrimSpace(csv), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected header + 3 rows, got %d lines:\n%s", len(lines), csv)
	}
	if lines[0] != "player,status,chips,buy_in,net" {
		t.Fatalf("unexpected header: %q", lines[0])
	}
	// Sorted by chips descending: Alice (3200), =Evil,Player (2000), Bob (800)
	if lines[1] != "Alice,seated,3200,2000,1200" {
		t.Fatalf("unexpected row 1: %q", lines[1])
	}
	if lines[2] != `"'=Evil,Player",standing,2000,4000,-2000` {
		t.Fatalf("unexpected escaped/sanitized row 2: %q", lines[2])
	}
	if lines[3] != "Bob,seated,800,2000,-1200" {
		t.Fatalf("unexpected row 3: %q", lines[3])
	}
}

func TestOrderPayoutsLargestFirst(t *testing.T) {
	ordered := OrderPayouts([]Winner{
		{Player: Player{Name: "SideWinner", SeatIndex: 2}, Winnings: 300, PotIndex: 1},
		{Player: Player{Name: "Zero", SeatIndex: 3}, Winnings: 0, PotIndex: 2},
		{Player: Player{Name: "MainWinner", SeatIndex: 0}, Winnings: 1200, PotIndex: 0},
		{Player: Player{Name: "TieSecond", SeatIndex: 1}, Winnings: 300, PotIndex: 0},
	})
	if len(ordered) != 3 {
		t.Fatalf("expected 3 positive payouts, got %d", len(ordered))
	}
	if ordered[0].Player.Name != "MainWinner" || ordered[0].Winnings != 1200 {
		t.Fatalf("expected biggest pot winner first, got %+v", ordered[0])
	}
	if ordered[1].Player.Name != "TieSecond" || ordered[2].Player.Name != "SideWinner" {
		t.Fatalf("unexpected tie-break order: %+v, %+v", ordered[1], ordered[2])
	}
}

func TestActiveSubPotsMatchesDistributePotIndex(t *testing.T) {
	p1 := NewPlayerWithFunds("ShortStack", 0)
	p1.SeatIndex = 0
	p2 := NewPlayerWithFunds("MidStack", 0)
	p2.SeatIndex = 1
	p3 := NewPlayerWithFunds("DeepStack", 0)
	p3.SeatIndex = 2

	// Typical all-in state after createSidePot: MainPot is empty, two non-empty SidePots exist.
	hand := &Hand{
		Pot: Pot{
			MainPot: SubPot{Pot: 0, Players: map[string]struct{}{}},
			SidePots: []SubPot{
				{Pot: 600, Players: map[string]struct{}{"ShortStack": {}, "MidStack": {}, "DeepStack": {}}},
				{Pot: 400, Players: map[string]struct{}{"MidStack": {}, "DeepStack": {}}},
			},
		},
	}

	active := hand.Pot.ActiveSubPots()
	if len(active) != 2 || active[0].Pot != 600 || active[1].Pot != 400 {
		t.Fatalf("expected ActiveSubPots [600, 400], got %+v", active)
	}

	winners := hand.distributePots([][]*Player{{p1}, {p2}, {p3}})
	if len(winners) != 2 {
		t.Fatalf("expected 2 winners, got %d", len(winners))
	}
	if winners[0].PotIndex != 0 || winners[0].Winnings != 600 || winners[0].Player.Name != "ShortStack" {
		t.Fatalf("expected pot 0 -> ShortStack $600, got %+v", winners[0])
	}
	if winners[1].PotIndex != 1 || winners[1].Winnings != 400 || winners[1].Player.Name != "MidStack" {
		t.Fatalf("expected pot 1 -> MidStack $400, got %+v", winners[1])
	}
}

