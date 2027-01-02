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

func TestBettingDoneNotPrematureBeforeCallerMatchesAllIn(t *testing.T) {
	tbl := NewTableWithConfig(TableConfig{MinBet: 20, DefaultFunds: 2000})
	alice := NewPlayerWithFunds("Alice", 4000)
	bob := NewPlayerWithFunds("Bob", 2000)
	if err := tbl.SitDown(alice, 0); err != nil {
		t.Fatal(err)
	}
	if err := tbl.SitDown(bob, 1); err != nil {
		t.Fatal(err)
	}
	if err := tbl.NewHand(); err != nil {
		t.Fatal(err)
	}
	if err := tbl.StartHand(); err != nil {
		t.Fatal(err)
	}
	// Make the 2000-chip player shove all-in first (or call/shove depending on turn).
	first := RingToPlayer(tbl.Hand.Round.BetTurn)
	if first.Name == "Alice" {
		if err := tbl.Hand.PlayerAction(alice, RoundAction{Call, 20}, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := tbl.Hand.PlayerAction(bob, RoundAction{AllIn, 0}, true); err != nil {
		t.Fatal(err)
	}
	if tbl.BettingDone() {
		t.Fatalf("BettingDone must stay false while Alice has not yet matched Bob's all-in (prevents hole-card leak)")
	}
	if err := tbl.Hand.PlayerAction(alice, RoundAction{Call, 2000}, true); err != nil {
		t.Fatal(err)
	}
	if !tbl.BettingDone() {
		t.Fatalf("expected BettingDone to be true after Alice calls Bob's all-in")
	}
}

func TestUncalledExcessAllInRefundedImmediately(t *testing.T) {
	tbl := NewTableWithConfig(TableConfig{MinBet: 20, DefaultFunds: 2000})
	alice := NewPlayerWithFunds("Alice", 4000)
	bob := NewPlayerWithFunds("Bob", 2000)
	if err := tbl.SitDown(alice, 0); err != nil {
		t.Fatal(err)
	}
	if err := tbl.SitDown(bob, 1); err != nil {
		t.Fatal(err)
	}
	if err := tbl.NewHand(); err != nil {
		t.Fatal(err)
	}
	if err := tbl.StartHand(); err != nil {
		t.Fatal(err)
	}

	first := RingToPlayer(tbl.Hand.Round.BetTurn)
	second := bob
	if first == bob {
		second = alice
	}
	if err := tbl.Hand.PlayerAction(first, RoundAction{AllIn, 0}, true); err != nil {
		t.Fatal(err)
	}
	if err := tbl.Hand.PlayerAction(second, RoundAction{AllIn, 0}, true); err != nil {
		t.Fatal(err)
	}

	active := tbl.Hand.Pot.ActiveSubPots()
	if len(active) != 1 || active[0].Pot != 4000 {
		t.Fatalf("expected single $4000 contested pot after 2k vs 4k all-in, got %+v", active)
	}
	if alice.Funds != 2000 {
		t.Fatalf("expected Alice's uncalled $2000 excess to be refunded immediately, got Funds=%d", alice.Funds)
	}
	if bob.Funds != 0 {
		t.Fatalf("expected Bob to have $0 behind, got %d", bob.Funds)
	}
}

func TestFoldedDeadStreetBetSlicedAroundAllInCap(t *testing.T) {
	tbl := NewTableWithConfig(TableConfig{MinBet: 20, DefaultFunds: 1000})
	a := NewPlayerWithFunds("A", 200)
	b := NewPlayerWithFunds("B", 1000)
	c := NewPlayerWithFunds("C", 1000)
	_ = tbl.SitDown(a, 0)
	_ = tbl.SitDown(b, 1)
	_ = tbl.SitDown(c, 2)
	if err := tbl.NewHand(); err != nil {
		t.Fatal(err)
	}
	if err := tbl.StartHand(); err != nil {
		t.Fatal(err)
	}
	// Reset bets cleanly to construct the exact 3-way scenario:
	// A ($200 all-in), B raises to $500, C raises to $900, B folds.
	a.Funds, a.BetAmount = 0, 200
	b.Funds, b.BetAmount = 500, 500
	c.Funds, c.BetAmount = 100, 900
	tbl.Hand.Round.CurrentBet = 900
	tbl.Hand.Pot = Pot{MainPot: SubPot{Players: map[string]struct{}{}}}
	// Position BetTurn on B and fold B.
	for i := 0; i < 3; i++ {
		if RingToPlayer(tbl.Hand.Round.BetTurn) == b {
			break
		}
		tbl.Hand.Round.BetTurn = tbl.Hand.Round.BetTurn.Next()
	}
	tbl.Hand.playerFold()
	tbl.Hand.createPots()

	active := tbl.Hand.Pot.ActiveSubPots()
	if len(active) != 2 {
		t.Fatalf("expected 2 sub-pots (main $600 + side $600), got %+v", active)
	}
	if active[0].Pot != 600 {
		t.Fatalf("expected A's eligible main pot to be $600 (capped at $200 each), got %d", active[0].Pot)
	}
	if active[1].Pot != 600 {
		t.Fatalf("expected C's side pot (C $300 + B dead $300) to be $600, got %d", active[1].Pot)
	}
	if c.Funds != 500 {
		t.Fatalf("expected C's uncalled $400 excess above B's $500 to be refunded (100+400=500), got %d", c.Funds)
	}
}

func TestActiveSubPotsChronologicalOrdering(t *testing.T) {
	pot := Pot{
		SidePots: []SubPot{{Pot: 600}},
		MainPot:  SubPot{Pot: 300},
	}
	active := pot.ActiveSubPots()
	if len(active) != 2 || active[0].Pot != 600 || active[1].Pot != 300 {
		t.Fatalf("expected oldest contested pot (SidePots[0]=$600) at index 0 and newer MainPot ($300) at index 1, got %+v", active)
	}
}

func TestRebuyClearsWantToStandUpAfterBust(t *testing.T) {
	tbl := NewTableWithConfig(TableConfig{MinBet: 20, DefaultFunds: 2000, AllowRebuy: true})
	alice := NewPlayerWithFunds("Alice", 200)
	if err := tbl.SitDown(alice, 0); err != nil {
		t.Fatal(err)
	}
	alice.Funds = 0
	alice.WantToStandUp = true // Set by FinishHand when Alice busted
	funds, err := tbl.RebuyPlayer("Alice", true)
	if err != nil {
		t.Fatalf("expected RebuyPlayer to succeed, got %v", err)
	}
	if funds != 2000 {
		t.Fatalf("expected funds=2000, got %d", funds)
	}
	if alice.WantToStandUp {
		t.Fatalf("expected WantToStandUp to be cleared after rebuy")
	}
	standers := tbl.HandleStanders()
	if len(standers) != 0 {
		t.Fatalf("expected Alice to stay seated after rebuying, got standers=%v", standers)
	}
}

func TestThreeWaySplitOddChipsDistributedOneEach(t *testing.T) {
	p1 := NewPlayerWithFunds("P1", 0)
	p2 := NewPlayerWithFunds("P2", 0)
	p3 := NewPlayerWithFunds("P3", 0)
	hand := &Hand{
		Pot: Pot{
			MainPot: SubPot{
				Pot:     101,
				Players: map[string]struct{}{"P1": {}, "P2": {}, "P3": {}},
			},
		},
	}
	winners := hand.distributePots([][]*Player{{p1, p2, p3}})
	if len(winners) != 3 {
		t.Fatalf("expected 3 winners, got %d", len(winners))
	}
	if winners[0].Winnings != 34 || winners[1].Winnings != 34 || winners[2].Winnings != 33 {
		t.Fatalf("expected [34, 34, 33] split for $101, got [%d, %d, %d]", winners[0].Winnings, winners[1].Winnings, winners[2].Winnings)
	}
}

func TestSoleBetterCappedAgainstAllInAndUncalledReturnReported(t *testing.T) {
	// Scenario A: Short stack ($100) shoves first; deep stack ($1000) is capped at calling $100.
	t.Run("short_allin_first_caps_deep_stack", func(t *testing.T) {
		tbl := NewTableWithConfig(TableConfig{MinBet: 20, DefaultFunds: 1000})
		short := NewPlayerWithFunds("Short", 100)
		deep := NewPlayerWithFunds("Deep", 1000)
		_ = tbl.SitDown(short, 0)
		_ = tbl.SitDown(deep, 1)
		_ = tbl.NewHand()
		_ = tbl.StartHand()

		if RingToPlayer(tbl.Hand.Round.BetTurn) == deep {
			if err := tbl.Hand.PlayerAction(deep, RoundAction{Call, 20}, true); err != nil {
				t.Fatal(err)
			}
		}
		if err := tbl.Hand.PlayerAction(short, RoundAction{AllIn, 0}, true); err != nil {
			t.Fatal(err)
		}
		// Even if a client sends AllIn, sole-better capping limits Deep's commitment to $100.
		if err := tbl.Hand.PlayerAction(deep, RoundAction{AllIn, 0}, true); err != nil {
			t.Fatal(err)
		}
		if deep.Funds != 900 {
			t.Fatalf("expected Deep to keep $900 behind without over-betting, got %d", deep.Funds)
		}
		if got := tbl.LastUncalledReturn(); got != nil {
			t.Fatalf("expected no uncalled return when capped at call, got %+v", got)
		}
		active := tbl.Hand.Pot.ActiveSubPots()
		if len(active) != 1 || active[0].Pot != 200 {
			t.Fatalf("expected single $200 pot, got %+v", active)
		}
	})

	// Scenario B: Deep stack ($1000) shoves first; short stack ($100) calls all-in -> $900 uncalled return reported.
	t.Run("deep_shoves_first_reports_uncalled_return", func(t *testing.T) {
		tbl := NewTableWithConfig(TableConfig{MinBet: 20, DefaultFunds: 1000})
		deep := NewPlayerWithFunds("Deep", 1000)
		short := NewPlayerWithFunds("Short", 100)
		_ = tbl.SitDown(deep, 0)
		_ = tbl.SitDown(short, 1)
		_ = tbl.NewHand()
		_ = tbl.StartHand()

		if RingToPlayer(tbl.Hand.Round.BetTurn) == short {
			if err := tbl.Hand.PlayerAction(short, RoundAction{Call, 20}, true); err != nil {
				t.Fatal(err)
			}
		}
		if err := tbl.Hand.PlayerAction(deep, RoundAction{AllIn, 0}, true); err != nil {
			t.Fatal(err)
		}
		if err := tbl.Hand.PlayerAction(short, RoundAction{AllIn, 0}, true); err != nil {
			t.Fatal(err)
		}
		if deep.Funds != 900 {
			t.Fatalf("expected Deep to have $900 refunded, got %d", deep.Funds)
		}
		uc := tbl.LastUncalledReturn()
		if uc == nil || uc.PlayerName != "Deep" || uc.SeatIndex != 0 || uc.Amount != 900 {
			t.Fatalf("expected UncalledReturn{Deep, seat 0, $900}, got %+v", uc)
		}
		active := tbl.Hand.Pot.ActiveSubPots()
		if len(active) != 1 || active[0].Pot != 200 {
			t.Fatalf("expected single $200 pot, got %+v", active)
		}
		// Subsequent street createPots() with no new bets must clear LastUncalledReturn.
		tbl.Hand.createPots()
		if got := tbl.LastUncalledReturn(); got != nil {
			t.Fatalf("expected LastUncalledReturn cleared on subsequent street, got %+v", got)
		}
	})
}



