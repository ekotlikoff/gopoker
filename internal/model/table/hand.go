package model

import (
	"container/ring"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math/big"

	"github.com/chehsunliu/poker"
)

const (
	// AllIn takes the player all in
	AllIn = ActionType(iota)
	// Raise the current bet
	Raise
	// Call the current bet
	Call
	// Check the current bet
	Check
	// Fold your hand
	Fold
)

type (
	// Hand can be played and winners will be identified
	Hand struct {
		// TableConfig defines nuances of play
		TableConfig TableConfig
		// Deck of cards (excluded from JSON serialization so undealt cards are never leaked)
		Deck  poker.Deck   `json:"-"`
		cards []poker.Card `json:"-"`
		// Board shared cards
		Board []poker.Card
		// Round is the current round of betting
		Round *Round
		// If the round of betting ended with a fold
		RoundEndedWithFold bool
		// Players in the hand (excluded from JSON to avoid *ring.Ring cycle and hole leaks)
		Players *ring.Ring `json:"-"`
		// Pot of winnings
		Pot Pot
		// FirstToBet bets first
		FirstToBet *ring.Ring `json:"-"`
		// If dealing is still needed but no more betting, e.g. players are all in
		BettingDone bool
		// If no more dealing is needed for the hand
		HandDone bool
		// ActiveSeats lists seat indices currently active (not folded) in the hand.
		ActiveSeats []int `json:",omitempty"`
		// LastUncalledReturn records any uncalled excess chips returned on the most recent createPots().
		LastUncalledReturn *UncalledReturn `json:"-"`
	}

	// Round is a cycle of betting, there are 4 in a hand: pre-flop, flop, turn, river
	Round struct {
		// BetTurn is betting next
		BetTurn *ring.Ring `json:"-"`
		// CurrentBet is the amount to call
		CurrentBet int
		// DeadBets records street bets from players who folded during this round
		// so createPots slices them accurately around any all-in caps.
		DeadBets []int `json:"-"`
		// If the round of betting is done
		RoundDone bool
	}

	// Winner is a winner of a hand including their winnings.
	Winner struct {
		Player   Player
		Winnings int
		PotIndex int
	}

	// ActionType an action a player can take during their turn in a round.
	ActionType int

	// RoundAction is a player's interaction with the table during their turn in a round.
	RoundAction struct {
		ActionType ActionType
		Bet        int
	}
)

// NewHand create a hand
func (t *Table) NewHand() error {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.Players[t.DealerIndex] == nil {
		if err := t.incrementDealerIndex(); err != nil {
			return err
		}
	}
	players, pot := t.playersForHand()
	if players == nil || players.Len() < MinPlayersToPlay {
		count := 0
		if players != nil {
			count = players.Len()
		}
		return fmt.Errorf("starthand: insufficient players (%d) to create hand", count)
	}
	t.Hand = &Hand{
		Deck:        poker.Deck{},
		TableConfig: t.TableConfig,
		Players:     players,
		Pot:         pot,
	}
	return nil
}

// ActivePlayerHands returns a copy of hole cards for all players still in the current hand,
// keyed by seat index.
func (t *Table) ActivePlayerHands() map[int][]poker.Card {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.Hand == nil || t.Hand.Players == nil {
		return nil
	}
	out := make(map[int][]poker.Card)
	t.Hand.Players.Do(func(v any) {
		p := v.(*Player)
		if len(p.Hole) > 0 {
			cards := make([]poker.Card, len(p.Hole))
			copy(cards, p.Hole)
			out[p.SeatIndex] = cards
		}
	})
	return out
}

// AllInPlayerHands returns hole cards keyed by seat index only for active players
// who are all-in (Funds <= 0), leaving non-all-in callers hidden unless they choose to show or win at showdown.
func (t *Table) AllInPlayerHands() map[int][]poker.Card {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.Hand == nil || t.Hand.Players == nil {
		return nil
	}
	out := make(map[int][]poker.Card)
	t.Hand.Players.Do(func(v any) {
		p := v.(*Player)
		if p.AllIn() && len(p.Hole) > 0 {
			cards := make([]poker.Card, len(p.Hole))
			copy(cards, p.Hole)
			out[p.SeatIndex] = cards
		}
	})
	return out
}

// FinishHand ends a hand and handles standing players up
func (t *Table) FinishHand() ([]Winner, int, error) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	finalBetterCount := t.Hand.BetterCount()
	winners, err := t.Hand.FinishHand()
	if err != nil {
		return nil, 0, err
	}
	// Clear player holes and handle standups
	t.Hand.Players.Do(func(p any) {
		player := p.(*Player)
		player.Hole = []poker.Card{}
		if player.Funds == 0 {
			player.WantToStandUp = true
		}
	})
	return winners, finalBetterCount, t.incrementDealerIndex()
}

// RingToPlayer converts from a ring buffer to a player
func RingToPlayer(ring *ring.Ring) *Player {
	return ring.Value.(*Player)
}

func newCryptoShuffledCards() ([]poker.Card, error) {
	ranks := "23456789TJQKA"
	suits := "shdc"
	deck := make([]poker.Card, 0, 52)
	for i := 0; i < len(ranks); i++ {
		for j := 0; j < len(suits); j++ {
			deck = append(deck, poker.NewCard(string([]byte{ranks[i], suits[j]})))
		}
	}
	for i := len(deck) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return nil, err
		}
		j := int(n.Int64())
		deck[i], deck[j] = deck[j], deck[i]
	}
	return deck, nil
}

func (hand *Hand) drawCards(n int) []poker.Card {
	if len(hand.cards) >= n {
		out := make([]poker.Card, n)
		copy(out, hand.cards[:n])
		hand.cards = hand.cards[n:]
		return out
	}
	return hand.Deck.Draw(n)
}

// StartHand start a hand
func (hand *Hand) StartHand() error {
	if hand.Players.Len() < MinPlayersToPlay {
		return fmt.Errorf("starthand: insufficient players (%d) to start hand", hand.Players.Len())
	}
	hand.HandDone = false
	log.Println("Dealing next hand, dealer is", hand.Dealer())
	cards, err := newCryptoShuffledCards()
	if err != nil {
		return fmt.Errorf("starthand: failed to shuffle deck: %w", err)
	}
	hand.cards = cards
	player := hand.Players
	for i := 0; i < hand.Players.Len(); i++ {
		hand.dealHole(RingToPlayer(player))
		player = player.Next()
	}
	hand.startBets()
	return nil
}

// Dealer gets current dealer
func (t *Table) Dealer() *Player {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.Hand.Dealer()
}

// Board gets the current board
func (t *Table) Board() []poker.Card {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.Hand.Board
}

// SetHandDone sets whether the hand is done
func (t *Table) SetHandDone(d bool) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.Hand.HandDone = d
}

// Dealer is the dealer of the hand
func (hand *Hand) Dealer() *Player {
	return RingToPlayer(hand.Players)
}

// SmallBlind is the small blind of the hand
func (hand *Hand) SmallBlind() *Player {
	// Small blind is always to the left of the dealer, except during heads-up play.
	if hand.Players.Len() == 2 {
		return RingToPlayer(hand.Players)
	}
	return RingToPlayer(hand.Players.Next())
}

// BigBlind is the big blind of the hand
func (hand *Hand) bigBlindRing() *ring.Ring {
	// Big blind is always two from the dealer, except during heads-up play.
	if hand.Players.Len() == 2 {
		return hand.Players.Next()
	}
	return hand.Players.Next().Next()
}

// BigBlind is the big blind of the hand
func (hand *Hand) BigBlind() *Player {
	return RingToPlayer(hand.bigBlindRing())
}

// BigBlindAmount is the amount for this hand's big blind.
func (hand *Hand) BigBlindAmount() int {
	return hand.TableConfig.MinBet
}

func (hand *Hand) takeBlinds() {
	sb := hand.SmallBlind()
	sbAmt := min(sb.Funds, hand.TableConfig.MinBet/2)
	sb.Funds -= sbAmt
	sb.BetAmount = sbAmt

	bb := hand.BigBlind()
	bbAmt := min(bb.Funds, hand.TableConfig.MinBet)
	bb.Funds -= bbAmt
	bb.BetAmount = bbAmt

	if hand.Players.Len() == 2 {
		if (sb.AllIn() && bb.AllIn()) ||
			(sb.AllIn() && bb.BetAmount >= sb.BetAmount) ||
			(bb.AllIn() && sb.BetAmount >= bb.BetAmount) {
			hand.Round.RoundDone = true
			hand.BettingDone = true
		}
	}
}

func (hand *Hand) startBets() {
	hand.FirstToBet = nil
	hand.Round = &Round{
		BetTurn: hand.Players,
	}
	log.Println("board length", len(hand.Board))
	if len(hand.Board) == 0 {
		hand.Round.CurrentBet = hand.TableConfig.MinBet
		hand.takeBlinds()
		// Play always starts left of the big blind.
		hand.Round.BetTurn = hand.bigBlindRing()
	} else {
		hand.Round.CurrentBet = 0
		hand.Round.BetTurn = hand.Players
	}
	hand.nextBetter()
}

func (hand *Hand) playerBet(player *Player, bet int) error {
	allIn := bet == player.Funds+player.BetAmount
	raise := bet > hand.Round.CurrentBet
	if bet < player.BetAmount {
		return errors.New("insufficient bet")
	} else if bet-player.BetAmount > player.Funds {
		return errors.New("insufficient funds")
	} else if bet < hand.Round.CurrentBet && !allIn {
		return errors.New("insufficient bet")
	} else if raise {
		if !allIn && bet-hand.Round.CurrentBet < hand.TableConfig.MinBet {
			return errors.New("cannot raise less than the big blind")
		}
		hand.Round.CurrentBet = bet
		hand.FirstToBet = hand.Round.BetTurn
	}
	if hand.FirstToBet == nil {
		hand.FirstToBet = hand.Round.BetTurn
	}
	player.Funds -= (bet - player.BetAmount)
	player.BetAmount = bet
	return nil
}

// PlayerAction handles a player action
func (hand *Hand) PlayerAction(
	player *Player, action RoundAction, handlePots bool) error {
	if hand.Round == nil {
		return errors.New("playeraction: there is no round")
	} else if hand.Round.RoundDone {
		return errors.New("playeraction: the round is done")
	} else if RingToPlayer(hand.Round.BetTurn) != player || hand.Round.RoundDone {
		return errors.New("playeraction: it's not your turn to bet")
	}
	soleBetter := hand.BetterCount() == 1 && !player.AllIn()
	var err error
	switch action.ActionType {
	case Check:
		if player.BetAmount < hand.Round.CurrentBet {
			return errors.New("cannot check; must call or fold")
		}
		err = hand.playerBet(player, player.BetAmount)
	case Call:
		callBet := min(hand.Round.CurrentBet, player.Funds+player.BetAmount)
		err = hand.playerBet(player, callBet)
	case AllIn:
		if soleBetter && player.Funds+player.BetAmount > hand.Round.CurrentBet {
			callBet := min(hand.Round.CurrentBet, player.Funds+player.BetAmount)
			err = hand.playerBet(player, callBet)
		} else {
			action.Bet = player.Funds + player.BetAmount
			if player.Funds != action.Bet-player.BetAmount {
				return fmt.Errorf("playeraction: this is not an all in, funds=%d bet=%d",
					player.Funds, action.Bet)
			}
			err = hand.playerBet(player, action.Bet)
		}
	case Raise:
		if soleBetter && action.Bet > hand.Round.CurrentBet {
			callBet := min(hand.Round.CurrentBet, player.Funds+player.BetAmount)
			err = hand.playerBet(player, callBet)
		} else {
			err = hand.playerBet(player, action.Bet)
		}
	case Fold:
		hand.playerFold()
	default:
		return fmt.Errorf("playeraction: invalid action type %d", action.ActionType)
	}
	if err != nil {
		return err
	}
	hand.checkForBettingCompletion()
	hand.nextBetter()
	if hand.Round.RoundDone && handlePots {
		hand.createPots()
	}
	return nil
}

func (hand *Hand) checkForBettingCompletion() {
	if hand.Players.Len() == 1 {
		// If there is only 1 player left, the hand is done
		hand.HandDone = true
		hand.Round.RoundDone = true
		hand.RoundEndedWithFold = true
	} else if len(hand.Pot.MainPot.Players) == 1 {
		// If there is only one player remaining on the main pot, betting is over right now
		hand.BettingDone = true
		hand.Round.RoundDone = true
	} else if hand.BetterCount() == 0 {
		hand.BettingDone = true
		hand.Round.RoundDone = true
	} else if hand.BetterCount() == 1 {
		// If only 1 non-all-in player remains, betting is done only once they have matched CurrentBet.
		better := hand.Round.BetTurn
		for i := 0; i < better.Len(); i++ {
			p := RingToPlayer(better)
			if !p.AllIn() {
				if p.BetAmount >= hand.Round.CurrentBet {
					hand.BettingDone = true
					hand.Round.RoundDone = true
				}
				break
			}
			better = better.Next()
		}
	}
}

func (hand *Hand) nextBetter() {
	if hand.Round.RoundDone {
		log.Println("Skipping nextbetter because round is done")
		return
	}
	better := hand.Round.BetTurn.Next()
	for i := 0; i < better.Len(); i++ {
		player := RingToPlayer(better)
		if hand.FirstToBet != nil && player == RingToPlayer(hand.FirstToBet) {
			log.Println("Back to firsttobet, ending the round", player.Name)
			break
		} else if !player.AllIn() {
			log.Println("Found better", RingToPlayer(better).Name)
			hand.Round.BetTurn = better
			return
		}
		better = better.Next()
	}
	log.Println("Round done")
	hand.Round.RoundDone = true
	if len(hand.Board) == 5 {
		hand.HandDone = true
	}
}

func (hand *Hand) playerFold() {
	player := RingToPlayer(hand.Round.BetTurn)
	player.Hole = []poker.Card{}
	if player.BetAmount > 0 {
		hand.Round.DeadBets = append(hand.Round.DeadBets, player.BetAmount)
		player.BetAmount = 0
	}
	for _, pot := range append(hand.Pot.SidePots, hand.Pot.MainPot) {
		delete(pot.Players, player.Name)
	}
	if hand.Round.BetTurn == hand.Players {
		hand.Players = hand.Players.Prev()
	}
	hand.Round.BetTurn = hand.Round.BetTurn.Prev()
	hand.Round.BetTurn.Unlink(1)
}

// BetterCount determines the number of betters
func (hand *Hand) BetterCount() int {
	betters := 0
	better := hand.Round.BetTurn
	for i := 0; i < better.Len(); i++ {
		player := RingToPlayer(better)
		if !player.AllIn() {
			betters++
		}
		better = better.Next()
	}
	return betters
}

// HandDone return whether the hand is done
func (t *Table) HandDone() bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.Hand.HandDone
}

// Deal deals a hand
func (t *Table) Deal() error {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.Hand.Deal()
}

// Deal adds shared cards on the board
func (hand *Hand) Deal() error {
	if !hand.Round.RoundDone {
		return errors.New("deal: currently betting")
	} else if len(hand.Board) >= 5 {
		return errors.New("dealing is done")
	}
	cardsToDraw := 3
	if len(hand.Board) >= 3 {
		cardsToDraw = 1
	}
	hand.Board = append(hand.Board, hand.drawCards(cardsToDraw)...)
	if !hand.BettingDone {
		hand.Round.RoundDone = false
		hand.startBets()
	} else {
		hand.Round.RoundDone = true
		hand.HandDone = len(hand.Board) == 5
	}
	return nil
}

// FinishHand is called when all betting is complete and the pot should be
// distributed.
func (hand *Hand) FinishHand() ([]Winner, error) {
	if hand.Round == nil {
		return nil, errors.New("finishhand: there is no round")
	} else if !hand.Round.RoundDone || !hand.HandDone {
		return nil, errors.New("finishhand: table is currently betting")
	}
	log.Println("Distributing pots")
	playerRanking := hand.getPlayerRanking()
	winners := hand.distributePots(playerRanking)
	// If the hand ended with a fold, the player does not show their cards by default.
	// TODO give player the option to always show their cards.
	if hand.RoundEndedWithFold {
		for i := range winners {
			winners[i].Player.Hole = nil
			winners[i].Player.HandRank = 0
		}
	}
	// Clear board and distributed pot
	hand.Board = []poker.Card{}
	hand.Pot = Pot{}
	hand.LastUncalledReturn = nil
	hand.RoundEndedWithFold = false
	return winners, nil
}

// LastUncalledReturn returns a copy of the most recent uncalled excess bet returned
// during createPots(), or nil if none occurred on the last street.
func (t *Table) LastUncalledReturn() *UncalledReturn {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.Hand == nil || t.Hand.LastUncalledReturn == nil {
		return nil
	}
	cp := *t.Hand.LastUncalledReturn
	return &cp
}

func (hand *Hand) dealHole(player *Player) {
	player.Hole = hand.drawCards(2)
}

// String the hand's string
func (hand *Hand) String() string {
	out := ""
	if hand.Round != nil && hand.Round.RoundDone {
		out += "RoundOver\n"
	}
	if len(hand.Board) > 0 {
		out += "Board="
		for _, c := range hand.Board {
			out += fmt.Sprint(c) + " "
		}
		out += "\n"
	}
	for _, pot := range append(hand.Pot.SidePots, hand.Pot.MainPot) {
		if pot.Pot != 0 {
			out += "Pot=" + fmt.Sprint(pot.Pot) +
				", player_count=" + fmt.Sprint(len(pot.Players)) + "\n"
		}
	}
	hand.Players.Do(func(v any) {
		p := v.(*Player)
		out += fmt.Sprint(p)
		if hand.Round != nil && p == RingToPlayer(hand.Round.BetTurn) {
			out += " (B) "
		}
		if p == hand.Dealer() {
			out += " (D) "
		}
		out += "\n"
	})
	return out
}

func (a ActionType) String() string {
	switch a {
	case AllIn:
		return "AllIn"
	case Raise:
		return "Raise"
	case Call:
		return "Call"
	case Check:
		return "Check"
	case Fold:
		return "Fold"
	default:
		return "unknown"
	}
}

func (ra RoundAction) String() string {
	return fmt.Sprintf("action: %s, bet: %d\n", ra.ActionType, ra.Bet)
}
