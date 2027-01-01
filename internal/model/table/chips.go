package model

import (
	"fmt"
	"sort"
	"strings"
)

type chipDenom struct {
	Value int
	Color string
}

var allChipDenoms = []chipDenom{
	{Value: 10000, Color: "brown"},
	{Value: 1000, Color: "yellow"},
	{Value: 500, Color: "blue"},
	{Value: 100, Color: "black"},
	{Value: 25, Color: "green"},
	{Value: 5, Color: "red"},
	{Value: 1, Color: "white"},
}

const (
	maxChipsPerStack = 7
	maxChipStacks    = 7
	maxTotalChips    = maxChipsPerStack * maxChipStacks
	chipSpriteSize   = 28
	chipStackStepY   = 3
)

// ChipStack is a single physical vertical stack of chips placed within a 2.5D cluster.
type ChipStack struct {
	Colors []string // bottom to top, 1..7 chips
	X      int      // left offset in px within canvas
	Y      int      // bottom offset in px within canvas (larger Y = farther back on the felt)
	Z      int      // column z-index (back rows lower, front rows higher)
}

// ChipCluster describes a multi-dimensional arrangement of 1..7 physical chip stacks.
type ChipCluster struct {
	Stacks []ChipStack
	Width  int
	Height int
}

type clusterSlot struct {
	X int
	Y int
	Z int
}

// Layouts grow organically from a single stack -> staggered pair -> 3D triangle ->
// half-circle arc -> 3/4 ring -> open ring -> full 7-stack circular cluster.
var clusterLayouts = map[int][]clusterSlot{
	1: {
		{X: 0, Y: 0, Z: 20},
	},
	2: {
		{X: 0, Y: 4, Z: 15},
		{X: 18, Y: 0, Z: 25},
	},
	3: {
		{X: 10, Y: 12, Z: 12},
		{X: 0, Y: 0, Z: 24},
		{X: 20, Y: 0, Z: 25},
	},
	4: {
		{X: 18, Y: 16, Z: 10},
		{X: 2, Y: 11, Z: 15},
		{X: 34, Y: 11, Z: 16},
		{X: 18, Y: 0, Z: 28},
	},
	5: {
		{X: 18, Y: 20, Z: 10},
		{X: 2, Y: 14, Z: 15},
		{X: 34, Y: 14, Z: 16},
		{X: 18, Y: 8, Z: 22},
		{X: 6, Y: 0, Z: 30},
	},
	6: {
		{X: 18, Y: 21, Z: 10},
		{X: 2, Y: 15, Z: 15},
		{X: 34, Y: 15, Z: 16},
		{X: 18, Y: 10, Z: 22},
		{X: 2, Y: 2, Z: 30},
		{X: 34, Y: 2, Z: 31},
	},
	7: {
		{X: 18, Y: 22, Z: 10},
		{X: 2, Y: 16, Z: 15},
		{X: 34, Y: 16, Z: 16},
		{X: 18, Y: 11, Z: 22},
		{X: 2, Y: 5, Z: 28},
		{X: 34, Y: 5, Z: 29},
		{X: 18, Y: 0, Z: 36},
	},
}

// PlanChipStacks decomposes amount into 1..7 visual stacks of chip sprite color names,
// scaling the maximum chip denomination to tableTotal so small-economy tables render
// satisfying multi-stack piles of smaller chips instead of 1-2 oversized chips.
func PlanChipStacks(amount, tableTotal int) [][]string {
	if amount <= 0 {
		return nil
	}
	if tableTotal <= 0 {
		tableTotal = amount * 2
	}

	// Cap denomination ceiling relative to the total chips in play at the table
	// (e.g., $400 table -> max $25 green; $4,000 table -> max $100 black).
	maxDenom := tableTotal / 16
	if maxDenom < 1 {
		maxDenom = 1
	}

	startIdx := len(allChipDenoms) - 1
	for i, d := range allChipDenoms {
		if d.Value <= maxDenom {
			startIdx = i
			break
		}
	}
	denoms := allChipDenoms[startIdx:]

	counts := make([]int, len(denoms))
	rem := amount
	totalChips := 0
	for i, d := range denoms {
		if rem <= 0 {
			break
		}
		c := rem / d.Value
		if c > 0 {
			counts[i] = c
			rem -= c * d.Value
			totalChips += c
		}
	}

	// Scale target chip count with the bet's share of total table chips so small bets stay
	// compact while big bets, all-ins, and huge pots grow organically toward a 5-7 stack circle.
	targetChips := 0
	switch {
	case amount*10 >= tableTotal*7: // >= 70% of table (huge pot / full all-in clash)
		targetChips = 42
	case amount*10 >= tableTotal*4: // >= 40% of table (big all-in)
		targetChips = 31
	case amount*10 >= tableTotal*2: // >= 20% of table (substantial raise / pot bet)
		targetChips = 20
	case amount*10 >= tableTotal: // >= 10% of table (medium bet)
		targetChips = 11
	}

	if targetChips > 0 && totalChips < targetChips {
		for i := 0; i < len(denoms)-1 && totalChips < targetChips; i++ {
			ratio := denoms[i].Value / denoms[i+1].Value
			delta := ratio - 1
			for counts[i] > 1 && totalChips+delta <= maxTotalChips && totalChips < targetChips {
				counts[i]--
				counts[i+1] += ratio
				totalChips += delta
			}
		}
	}

	// Arrange chips into up to 7 physical stacks of at most 7 chips each, keeping
	// same-color denominations neatly grouped when a fresh column is available.
	var stacks [][]string
	added := 0
	for i, d := range denoms {
		c := counts[i]
		if c <= 0 {
			continue
		}
		if len(stacks) > 0 && len(stacks[len(stacks)-1]) > 0 &&
			len(stacks[len(stacks)-1])+c > maxChipsPerStack &&
			len(stacks) < maxChipStacks {
			stacks = append(stacks, nil)
		}
		for j := 0; j < c && added < maxTotalChips; j++ {
			if len(stacks) == 0 || len(stacks[len(stacks)-1]) >= maxChipsPerStack {
				if len(stacks) >= maxChipStacks {
					break
				}
				stacks = append(stacks, nil)
			}
			idx := len(stacks) - 1
			stacks[idx] = append(stacks[idx], d.Color)
			added++
		}
		if added >= maxTotalChips {
			break
		}
	}
	return stacks
}

// PlanChipCluster produces a 2.5D multi-stack chip cluster whose shape and stack heights
// depend organically on the amount and table chip economy.
func PlanChipCluster(amount, tableTotal int) ChipCluster {
	rawStacks := PlanChipStacks(amount, tableTotal)
	n := len(rawStacks)
	if n == 0 {
		return ChipCluster{}
	}
	if n > maxChipStacks {
		rawStacks = rawStacks[:maxChipStacks]
		n = maxChipStacks
	}

	slots := clusterLayouts[n]
	stacks := make([]ChipStack, n)
	minX := slots[0].X
	maxRight := 0
	maxTop := 0

	for i, colors := range rawStacks {
		slot := slots[i]
		if slot.X < minX {
			minX = slot.X
		}
		stacks[i] = ChipStack{
			Colors: colors,
			X:      slot.X,
			Y:      slot.Y,
			Z:      slot.Z,
		}
	}

	for i := range stacks {
		stacks[i].X -= minX
		right := stacks[i].X + chipSpriteSize
		if right > maxRight {
			maxRight = right
		}
		top := stacks[i].Y + chipSpriteSize + (len(stacks[i].Colors)-1)*chipStackStepY
		if top > maxTop {
			maxTop = top
		}
	}

	return ChipCluster{
		Stacks: stacks,
		Width:  maxRight,
		Height: maxTop,
	}
}

// ChipCountCSVRow represents a single player row in the host's end-of-game payout CSV export.
type ChipCountCSVRow struct {
	Player string
	Status string // "seated" or "standing"
	Chips  int
	BuyIn  int
}

// FormatChipCountsCSV builds a clean, spreadsheet-safe CSV sorted by chip count descending
// so the host can easily settle payouts at the end of a session.
func FormatChipCountsCSV(rows []ChipCountCSVRow) string {
	sorted := make([]ChipCountCSVRow, len(rows))
	copy(sorted, rows)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Chips != sorted[j].Chips {
			return sorted[i].Chips > sorted[j].Chips
		}
		return sorted[i].Player < sorted[j].Player
	})

	var b strings.Builder
	b.WriteString("player,status,chips,buy_in,net\n")
	for _, r := range sorted {
		net := r.Chips - r.BuyIn
		b.WriteString(csvEscapeField(r.Player))
		b.WriteByte(',')
		b.WriteString(csvEscapeField(r.Status))
		b.WriteByte(',')
		b.WriteString(fmt.Sprintf("%d,%d,%d\n", r.Chips, r.BuyIn, net))
	}
	return b.String()
}

func csvEscapeField(s string) string {
	if len(s) > 0 {
		switch s[0] {
		case '=', '+', '-', '@', '\t', '\r':
			s = "'" + s
		}
	}
	if strings.ContainsAny(s, ",\"\n\r") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

// OrderPayouts filters winners with positive Winnings and sorts them largest payout first
// (tie-breaking by PotIndex then SeatIndex) so end-of-hand payouts animate sequentially
// starting with the biggest pot winner.
func OrderPayouts(winners []Winner) []Winner {
	out := make([]Winner, 0, len(winners))
	for _, w := range winners {
		if w.Winnings > 0 {
			out = append(out, w)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Winnings != out[j].Winnings {
			return out[i].Winnings > out[j].Winnings
		}
		if out[i].PotIndex != out[j].PotIndex {
			return out[i].PotIndex < out[j].PotIndex
		}
		return out[i].Player.SeatIndex < out[j].Player.SeatIndex
	})
	return out
}
