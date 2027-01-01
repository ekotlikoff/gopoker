package model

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
	maxChipStacks    = 3
	maxTotalChips    = maxChipsPerStack * maxChipStacks
)

// PlanChipStacks decomposes amount into 1..3 visual stacks of chip sprite color names,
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

	// For meaningful bets (>= 10% of table chips), break a few high-value chips into the
	// next lower denomination when the pile is sparse so big bets/all-ins build multiple stacks.
	if amount >= tableTotal/10 && totalChips < 14 {
		for i := 0; i < len(denoms)-1 && totalChips < 14; i++ {
			ratio := denoms[i].Value / denoms[i+1].Value
			delta := ratio - 1
			for counts[i] > 1 && totalChips+delta <= maxTotalChips && totalChips < 14 {
				counts[i]--
				counts[i+1] += ratio
				totalChips += delta
			}
		}
	}

	// Arrange chips into up to 3 physical stacks of at most 7 chips each, keeping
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
