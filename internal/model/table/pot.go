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
	if hand.Round.CurrentBet == 0 {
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
	for i, player := range playersAscBet {
		if player.AllIn() && player.BetAmount > 0 {
			hand.createSidePot(player, playersAscBet, i)
		} else if player.BetAmount > 0 {
			hand.Pot.MainPot.Pot += player.BetAmount
			hand.Pot.MainPot.Players[player.Name] = struct{}{}
		}
		player.BetAmount = 0
	}
	hand.Players.Do(func(p any) {
		player := p.(*Player)
		if !player.AllIn() {
			hand.Pot.MainPot.Players[player.Name] = struct{}{}
		}
	})
	hand.Round.CurrentBet = 0
}

func (hand *Hand) createSidePot(player *Player, playersAscBet []*Player, i int) {
	// Take bet amt out of everyone's funds, add to mainpot, move mainpot
	// to a sidepot, and create a new mainpot
	hand.Pot.MainPot.Pot += player.BetAmount
	hand.Pot.MainPot.Players[player.Name] = struct{}{}
	for _, p := range playersAscBet[i+1:] {
		p.BetAmount -= player.BetAmount
		hand.Pot.MainPot.Players[p.Name] = struct{}{}
		hand.Pot.MainPot.Pot += player.BetAmount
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

// ActiveSubPots returns all non-empty sub-pots in the exact order that
// distributePots assigns Winner.PotIndex (0, 1, 2, ...).
func (p Pot) ActiveSubPots() []SubPot {
	all := append([]SubPot{p.MainPot}, p.SidePots...)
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
				for i, p := range winners {
					winnings := minWinnings
					if i == len(winners)-1 {
						winnings = pot.Pot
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
