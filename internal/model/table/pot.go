package model

import (
	"sort"

	"github.com/chehsunliu/poker"
)

type (
	// Pot is the money in the Hand that is yet to be distributed
	Pot struct {
		MainPot  SubPot
		SidePots []SubPot
	}

	// SubPot is one of potentially multiple pots and identifies the players in the running to win it
	SubPot struct {
		Players map[string]struct{}
		Pot     int
	}

	// UncalledReturn records uncalled excess chips returned to the unique highest
	// bettor when a betting round ends.
	UncalledReturn struct {
		PlayerName string
		SeatIndex  int
		Amount     int
	}
)

// Clone returns a deep copy of the Pot so callers can serialize it without racing mutations.
func (p Pot) Clone() Pot {
	cloneSubPot := func(sp SubPot) SubPot {
		cp := SubPot{Pot: sp.Pot}
		if sp.Players != nil {
			cp.Players = make(map[string]struct{}, len(sp.Players))
			for k := range sp.Players {
				cp.Players[k] = struct{}{}
			}
		}
		return cp
	}
	out := Pot{MainPot: cloneSubPot(p.MainPot)}
	if len(p.SidePots) > 0 {
		out.SidePots = make([]SubPot, len(p.SidePots))
		for i, sp := range p.SidePots {
			out.SidePots[i] = cloneSubPot(sp)
		}
	}
	return out
}

func (hand *Hand) createPots() {
	hand.LastUncalledReturn = nil
	if hand.Round.CurrentBet == 0 && len(hand.Round.DeadBets) == 0 {
		return
	}
	playersAscBet := []*Player{}
	hand.Players.Do(func(p any) {
		if p.(*Player).BetAmount > 0 {
			playersAscBet = append(playersAscBet, p.(*Player))
		}
	})
	sort.Slice(playersAscBet, func(i, j int) bool {
		return playersAscBet[i].BetAmount < playersAscBet[j].BetAmount
	})

	// Refund any uncalled excess from the unique highest active bettor before slicing pots
	// so unequal all-ins (e.g. $100 vs $1000) return the uncalled portion immediately instead of
	// creating a phantom 1-player side pot.
	if hand.Players.Len() > 1 && len(playersAscBet) > 0 {
		secondMax := 0
		if len(playersAscBet) >= 2 {
			secondMax = playersAscBet[len(playersAscBet)-2].BetAmount
		}
		for _, db := range hand.Round.DeadBets {
			if db > secondMax {
				secondMax = db
			}
		}
		highest := playersAscBet[len(playersAscBet)-1]
		if highest.BetAmount > secondMax {
			excess := highest.BetAmount - secondMax
			highest.Funds += excess
			highest.BetAmount -= excess
			hand.LastUncalledReturn = &UncalledReturn{
				PlayerName: highest.Name,
				SeatIndex:  highest.SeatIndex,
				Amount:     excess,
			}
		}
	}

	for i, player := range playersAscBet {
		if player.BetAmount <= 0 {
			continue
		}
		if player.AllIn() {
			hand.createSidePot(player, playersAscBet, i)
		} else {
			hand.Pot.MainPot.Pot += player.BetAmount
			hand.Pot.MainPot.Players[player.Name] = struct{}{}
		}
		player.BetAmount = 0
	}
	for _, db := range hand.Round.DeadBets {
		if db > 0 {
			hand.Pot.MainPot.Pot += db
		}
	}
	hand.Round.DeadBets = nil

	hand.Players.Do(func(p any) {
		player := p.(*Player)
		if !player.AllIn() || hand.Players.Len() == 1 {
			hand.Pot.MainPot.Players[player.Name] = struct{}{}
		}
	})
	hand.Round.CurrentBet = 0
}

func (hand *Hand) createSidePot(player *Player, playersAscBet []*Player, i int) {
	// Take up to player's all-in cap from every contributor (active and folded on this street),
	// add to mainpot, move mainpot into SidePots, and create a fresh mainpot.
	capAmt := player.BetAmount
	hand.Pot.MainPot.Pot += capAmt
	hand.Pot.MainPot.Players[player.Name] = struct{}{}
	for _, p := range playersAscBet[i+1:] {
		take := capAmt
		if p.BetAmount < take {
			take = p.BetAmount
		}
		p.BetAmount -= take
		hand.Pot.MainPot.Players[p.Name] = struct{}{}
		hand.Pot.MainPot.Pot += take
	}
	for j := range hand.Round.DeadBets {
		take := capAmt
		if hand.Round.DeadBets[j] < take {
			take = hand.Round.DeadBets[j]
		}
		hand.Round.DeadBets[j] -= take
		hand.Pot.MainPot.Pot += take
	}
	hand.Pot.SidePots = append(hand.Pot.SidePots, hand.Pot.MainPot)
	hand.Pot.MainPot = SubPot{make(map[string]struct{}), 0}
}

func (hand *Hand) getPlayerRanking() [][]*Player {
	var pRank []*Player
	if hand.Players.Len() == 1 {
		return [][]*Player{{RingToPlayer(hand.Players)}}
	}
	hand.Players.Do(func(p any) {
		player := p.(*Player)
		cards := make([]poker.Card, 0, len(hand.Board)+len(player.Hole))
		cards = append(cards, hand.Board...)
		cards = append(cards, player.Hole...)
		player.HandRank = poker.Evaluate(cards)
		pRank = append(pRank, player)
	})
	sort.Slice(pRank, func(p1 int, p2 int) bool {
		return pRank[p1].HandRank < pRank[p2].HandRank
	})
	playerRanking := [][]*Player{}
	playerRanking = append(playerRanking, []*Player{pRank[0]})
	rating := pRank[0].HandRank
	rank := 0
	for _, p := range pRank[1:] {
		if rating == p.HandRank {
			playerRanking[rank] = append(playerRanking[rank], p)
		} else {
			rank++
			playerRanking = append(playerRanking, []*Player{p})
		}
		rating = p.HandRank
	}
	return playerRanking
}

// ActiveSubPots returns all non-empty sub-pots in stable chronological order
// (oldest side pots first, active main pot last), matching Winner.PotIndex (0, 1, 2, ...).
func (p Pot) ActiveSubPots() []SubPot {
	all := make([]SubPot, 0, len(p.SidePots)+1)
	all = append(all, p.SidePots...)
	all = append(all, p.MainPot)
	out := make([]SubPot, 0, len(all))
	for _, sp := range all {
		if sp.Pot > 0 {
			out = append(out, sp)
		}
	}
	return out
}

func (hand *Hand) distributePots(playerRanking [][]*Player) []Winner {
	var out []Winner
	for potIdx, pot := range hand.Pot.ActiveSubPots() {
		for _, pRanking := range playerRanking {
			winners := []*Player{}
			for _, p := range pRanking {
				if _, ok := pot.Players[p.Name]; ok {
					winners = append(winners, p)
				}
			}
			if len(winners) > 0 {
				minWinnings := pot.Pot / len(winners)
				rem := pot.Pot % len(winners)
				for i, p := range winners {
					winnings := minWinnings
					if i < rem {
						winnings++
					}
					pot.Pot -= winnings
					p.Funds += winnings
					out = append(out, Winner{Player: *p, Winnings: winnings, PotIndex: potIdx})
				}
				break
			}
		}
	}
	return out
}
