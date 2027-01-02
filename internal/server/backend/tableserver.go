package tableserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"math"
	"sync"
	"time"

	"github.com/chehsunliu/poker"
	model "github.com/ekotlikoff/gopoker/internal/model/table"
)

const (
	// Stand is a player's attempt to stand up from the table.
	Stand = TableActionType(iota)
	// Sit is a player's attempt to sit at the table.
	Sit
	// Leave is a player's attempt to leave a table.
	Leave
	// Join is a player's attempt to join a table.
	Join
	// Create is a player's attempt to create a new table.
	Create
	// Start is a player's attempt to start a table's play.
	Start
	// Pause is a player's attempt to pause a table's play.
	Pause
	// Unpause is a player's attempt to unpause a table's play.
	Unpause
	// Refresh is a request for full state, for example after a browser refresh.
	Refresh
	// SetChipCount is the admin's setting of a player's chips.
	SetChipCount
	// Kick is the admin's action to force-stand or remove an AFK player.
	Kick
	// TransferAdmin hands table leadership to another player at the table.
	TransferAdmin
	// UpdateBlinds updates the table's big blind starting on the next hand.
	UpdateBlinds
	// Rebuy tops up a player's chips to the table starting stack when not active in a hand.
	Rebuy
	// CancelStand cancels a player's pending stand-up request before the next hand.
	CancelStand
	// ToggleRebuy lets the table leader enable or disable player rebuys.
	ToggleRebuy
	// ShowCards lets a player voluntarily reveal their hole cards during an all-in runout or after the hand ends.
	ShowCards
	// UpdateBlindSchedule lets the table leader enable, adjust, or disable automatic blind escalation.
	UpdateBlindSchedule

	defaultBigBlind         = 20
	maxBigBlind             = 10000
	defaultStartingChips    = 2000
	defaultTimeToBet        = time.Second * 30
	defaultTimeBetweenHands = time.Second * 5
	foldTimeBetweenHands    = time.Millisecond * 3500
	maxTimeBetweenHands     = time.Second * 15
	defaultTimeBetweenDeals = time.Millisecond * 1050
	allInTimeBetweenDeals   = time.Second * 2
	preShowdownDelay        = time.Millisecond * 700
	maxConcurrentTables     = 10
	maxConsecutiveTimeouts  = 2
)

// Various types of updates that can be sent to a client.
const (
	// NewHandUpdateT is the newest hand, and the player's hand.
	NewHandUpdateT = PlayerUpdateType(iota)
	// RoundUpdateT is the most recent RoundAction made by an opponent.
	RoundUpdateT
	// BetUpdateT is a notification to the current better that the table is awaiting their bet.
	BetUpdateT
	// DealUpdateT is the new set of community cards.
	DealUpdateT
	// PotUpdateT is the latest pot, divied up between potential side pots.
	PotUpdateT
	// HandOverUpdateT is the result of the latest hand.
	HandOverUpdateT
	// FullUpdateT is the full update including the entire table's state.
	FullUpdateT
	// TableUpdateT is a table action e.g. a pause, someone standing up, etc.
	TableUpdateT
	// StateUpdateT is an update to table state - table no longer playing, etc.
	StateUpdateT
)

type (
	clock interface {
		now() time.Time
		sleep(time.Duration)
		after(time.Duration) <-chan time.Time
	}
	// TableConfig defines the TableServer's opinion of how a given Table should be run.
	TableConfig struct {
		TimeToBet             time.Duration
		NoTimer               bool
		TimeBetweenHands      time.Duration
		TimeBetweenDeals      time.Duration
		BlindIncreaseInterval time.Duration `json:",omitempty"`
		ModelConfig           model.TableConfig
	}
	// StateUpdate is an update to the table's state, for things that don't happen immediately or based
	// on a clear user action.
	// For example: folks looking to stand start standing after a hand, the table stops playing due to
	// too few players, leadership transfers to a new admin, AFK auto-stand, or blind escalation.
	StateUpdate struct {
		PlayStopped         bool
		NowStanding         []string
		NewAdmin            string        `json:",omitempty"`
		AutoStood           string        `json:",omitempty"`
		AutoStoodSeat       int           `json:",omitempty"`
		BlindLevel          int           `json:",omitempty"`
		NewBigBlind         int           `json:",omitempty"`
		NextBlindIncreaseIn time.Duration `json:",omitempty"`
	}
	// PlayerUpdateType is the type of table update sent to a client.
	PlayerUpdateType int
	// PlayerUpdate includes the various kinds of updates sent to a client.
	PlayerUpdate struct {
		// Type is the type of the update.
		Type PlayerUpdateType
		// Hole is the player's hole in the newest hand.
		Hole []poker.Card
		// BigBlind is the big blind for the current hand.
		BigBlind int
		// BlindLevel is the current tournament blind level (when escalation is enabled).
		BlindLevel int `json:",omitempty"`
		// NextBlindIncreaseIn is the remaining time until the next scheduled blind doubling.
		NextBlindIncreaseIn time.Duration `json:",omitempty"`
		// Dealer is the new hand's dealer.
		Dealer string
		// Board is the new set of community cards corresponding to a deal update.
		Board []poker.Card
		// Winners is the result of the latest hand.
		Winners []model.Winner
		// TimeBetweenHands is the amount of time the server will take before starting the next hand.
		TimeBetweenHands time.Duration
		// RoundAction is the round action for the current better.
		RoundAction model.RoundAction
		// CurrentBetter is the player that made the round action.
		CurrentBetter string
		// CurrentSeat is the relevant seat.
		CurrentSeat int
		// TimeRemaining to bet
		TimeRemaining time.Duration
		// TimeElapsed in bet
		TimeElapsed time.Duration
		// NoTimer indicates the table has turn timers disabled.
		NoTimer bool `json:",omitempty"`
		// CurrentBet is the street's current bet to match.
		CurrentBet int `json:",omitempty"`
		// CurrentBets is the current bets from each player.
		CurrentBets []int
		// CurrentFunds is the current funds for each player.
		CurrentFunds []int
		// Pot is the pot(s) in the hand.
		Pot model.Pot
		// UncalledReturn reports uncalled excess chips returned to the highest bettor on PotUpdateT.
		UncalledReturn *model.UncalledReturn `json:",omitempty"`
		// RoundDone marks whether the round of betting is done or not.
		RoundDone bool
		// RoundEndedWithFold marks whether the round of betting ended with a fold or not.
		RoundEndedWithFold bool
		// HandDone marks whether the hand is done.
		HandDone bool
		// BettingDone marks that all remaining betting is complete (e.g. all-in runout).
		BettingDone bool `json:",omitempty"`
		// Table contains the full table state, sent upon first connection.
		Table SerializableTable
		// TableAction is a table action that may be relevant to a client.
		TableAction TableAction
		// StateUpdate is an update to the table's state
		StateUpdate StateUpdate
		// ActiveSeats lists seats dealt into the active hand (for face-down card display).
		ActiveSeats []int `json:",omitempty"`
		// RevealedHands maps seat index to hole cards revealed during an all-in runout or via ShowCards.
		RevealedHands map[int][]poker.Card `json:",omitempty"`
	}
	seatHole struct {
		Seat  int
		Cards []poker.Card
	}
	// Player is a struct representing a client, containing channels for communications
	// between the client and the the TableServer.
	Player struct {
		playerModel *model.Player
		// Channel for requests from the client directed to the server.
		requestChan chan model.RoundAction
		// Channel for responses to requests from the client.
		responseChan chan RoundActionResponse
		// Channel for responses to requests from the client.
		tableResponseChan chan TableActionResponse
		// TableUpdateChan channel for updates to the Table's state.
		TableUpdateChan chan *PlayerUpdate
		// The player's current table if any
		table *Table
		// Only one client connected to the player at a time
		mutex sync.Mutex
		// True if there is a client connected to the player.
		connected bool
	}
	// SerializableTable is a serializable version of the table that contains information clients need.
	SerializableTable struct {
		Name                string
		TableConfig         TableConfig
		AdminName           string
		Table               model.SerializableTable
		Playing             bool
		Paused              bool
		CurrentBetter       string               `json:",omitempty"`
		CurrentSeat         int                  `json:",omitempty"`
		TimeRemaining       time.Duration        `json:",omitempty"`
		TimeElapsed         time.Duration        `json:",omitempty"`
		NoTimer             bool                 `json:",omitempty"`
		RevealedHands       map[int][]poker.Card `json:",omitempty"`
		BlindLevel          int                  `json:",omitempty"`
		NextBlindIncreaseIn time.Duration        `json:",omitempty"`
	}
	// Table is an instance of an ongoing game the TableServer is hosting.
	Table struct {
		name                string
		tableConfig         TableConfig
		adminName           string
		hasPassword         bool
		passwordHash        [32]byte
		mutex               sync.Mutex
		table               *model.Table
		clock               clock
		playing             bool
		pauseChan           chan TableAction
		unpauseChan         chan TableAction
		paused              bool
		players             map[string]*Player
		activeBetter        string
		activeSeat          int
		activeRemaining     time.Duration
		activeElapsed       time.Duration
		activeStart         time.Time
		handHoles           map[string]seatHole
		shownSeats          map[int][]poker.Card
		inShowWindow        bool
		consecutiveTimeouts map[string]int
		blindLevel          int
		blindLevelElapsed   time.Duration
		blindLevelStart     time.Time
	}
	// TableServer is the server that orchestrates one or more ongoing Tables.
	TableServer struct {
		tables       map[string]*Table
		tableActions chan TableAction
		clock        clock
		mutex        sync.Mutex
	}

	// TableActionType is the type of action a player can take on a table outside of an ongoing game.
	TableActionType int

	// TableAction is a player's request to the table outside the scope of a given round.
	TableAction struct {
		TableActionType TableActionType `json:"tableActionType"`
		TableName       string          `json:"tableName,omitempty"`
		Seat            int             `json:"seat,omitempty"`
		TableConfig     TableConfig     `json:"tableConfig,omitempty"`
		PlayerName      string          `json:"playerName,omitempty"`
		Amount          int             `json:"amount,omitempty"`
		Enabled         bool            `json:"enabled,omitempty"`
		Cards           []poker.Card    `json:"cards,omitempty"`
		Password        string          `json:"-"`
		player          *Player
	}

	// TableActionResponse is a resposne to a client's TableAction.
	TableActionResponse struct {
		Err         string
		TableAction TableAction
	}

	// RoundActionResponse is a resposne to a client's RoundAction.
	RoundActionResponse struct {
		Err string
	}
)

// DefaultTableConfig returns the default hosted table configuration ($10/$20 blinds, $2,000 starting stack).
func DefaultTableConfig() TableConfig {
	return TableConfig{
		TimeToBet:        defaultTimeToBet,
		TimeBetweenHands: defaultTimeBetweenHands,
		TimeBetweenDeals: defaultTimeBetweenDeals,
		ModelConfig: model.TableConfig{
			MinBet:       defaultBigBlind,
			DefaultFunds: defaultStartingChips,
			AllowRebuy:   true,
		},
	}
}

func defaultTableConfig() TableConfig {
	return DefaultTableConfig()
}

// NewPlayer creates a new Player.
func NewPlayer(name string) *Player {
	return &Player{
		playerModel:       model.NewPlayer(name),
		requestChan:       make(chan model.RoundAction),
		responseChan:      make(chan RoundActionResponse, 8),
		tableResponseChan: make(chan TableActionResponse, 8),
		TableUpdateChan:   make(chan *PlayerUpdate, 32),
	}
}

func (p *Player) sendTableResponse(resp TableActionResponse) {
	select {
	case p.tableResponseChan <- resp:
	default:
		log.Printf("Warning: dropping table action response for %s (channel full)", p.GetName())
	}
}

func (p *Player) sendRoundResponse(resp RoundActionResponse) {
	select {
	case p.responseChan <- resp:
	default:
		log.Printf("Warning: dropping round action response for %s (channel full)", p.GetName())
	}
}

type realTime struct{}

func (realTime) now() time.Time                         { return time.Now() }
func (realTime) sleep(d time.Duration)                  { time.Sleep(d) }
func (realTime) after(d time.Duration) <-chan time.Time { return time.After(d) }

// NewTableServer creates a new TableServer.
func NewTableServer() *TableServer {
	return NewTableServerWithTime(realTime{})
}

// NewTableServerWithTime creates a new TableServer with specified time implementations.
func NewTableServerWithTime(c clock) *TableServer {
	return &TableServer{
		tables:       make(map[string]*Table),
		tableActions: make(chan TableAction),
		clock:        c,
	}
}

// GetTables gets all the current tables
func (ts *TableServer) GetTables() map[string]*Table {
	ts.mutex.Lock()
	defer ts.mutex.Unlock()
	out := make(map[string]*Table, len(ts.tables))
	for k, v := range ts.tables {
		out[k] = v
	}
	return out
}

// SetPlayer sets the player on the TableAction
func (a *TableAction) SetPlayer(p *Player) *TableAction {
	a.player = p
	return a
}

// SendTableAction sends the TableServer an action.
func (ts *TableServer) SendTableAction(a TableAction) {
	ts.tableActions <- a
}

// Stop stops the table server
func (ts *TableServer) Stop() {
	close(ts.tableActions)
}

func (ts *TableServer) newTable(name string, config TableConfig, creator string, password string) error {
	if config.ModelConfig.MinBet < 2 || config.ModelConfig.MinBet%2 != 0 {
		config.ModelConfig.MinBet = defaultBigBlind
	}
	if config.ModelConfig.DefaultFunds < 10 {
		config.ModelConfig.DefaultFunds = defaultStartingChips
	}
	if !config.NoTimer && config.TimeToBet <= 0 {
		config.TimeToBet = defaultTimeToBet
	}
	if config.TimeBetweenHands < 0 {
		config.TimeBetweenHands = defaultTimeBetweenHands
	}
	if config.TimeBetweenDeals < 0 {
		config.TimeBetweenDeals = defaultTimeBetweenDeals
	}
	ts.mutex.Lock()
	defer ts.mutex.Unlock()
	if len(ts.tables) >= maxConcurrentTables {
		return errors.New("too many tables")
	} else if _, ok := ts.tables[name]; ok {
		return errors.New("duplicate name")
	}
	tbl := &Table{
		name: name, table: model.NewTableWithConfig(config.ModelConfig),
		adminName: creator, tableConfig: config,
		pauseChan:           make(chan TableAction),
		unpauseChan:         make(chan TableAction),
		players:             make(map[string]*Player),
		consecutiveTimeouts: make(map[string]int),
		clock:               ts.clock,
	}
	if password != "" {
		tbl.hasPassword = true
		tbl.passwordHash = sha256.Sum256([]byte(password))
	}
	ts.tables[name] = tbl
	return nil
}

// HasPassword reports whether joining this table requires a password.
func (t *Table) HasPassword() bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.hasPassword
}

func (t *Table) checkPassword(pw string) bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if !t.hasPassword {
		return true
	}
	h := sha256.Sum256([]byte(pw))
	return subtle.ConstantTimeCompare(t.passwordHash[:], h[:]) == 1
}

// JoinTableAction makes a Join action.
func JoinTableAction(t string, p *Player) TableAction {
	return JoinTableActionWithPassword(t, p, "")
}

// JoinTableActionWithPassword makes a Join action with an optional table password.
func JoinTableActionWithPassword(t string, p *Player, password string) TableAction {
	return TableAction{
		TableActionType: Join,
		TableName:       t,
		PlayerName:      p.GetName(),
		Password:        password,
		player:          p,
	}
}

// SitTableAction makes a Sit action.
func SitTableAction(t string, p *Player, s int) TableAction {
	return TableAction{
		TableActionType: Sit,
		TableName:       t,
		PlayerName:      p.GetName(),
		player:          p,
		Seat:            s,
	}
}

// StandTableAction makes a Stand action.
func StandTableAction(t string, p *Player) TableAction {
	return TableAction{
		TableActionType: Stand,
		TableName:       t,
		PlayerName:      p.GetName(),
		player:          p,
		Seat:            p.GetSeat(),
	}
}

// CreateTableAction makes a Create action.
func CreateTableAction(t string, p *Player) TableAction {
	return CreateTableActionWithConfig(t, p, defaultTableConfig(), "")
}

// CreateTableActionWithConfig makes a Create action with custom settings and optional password.
func CreateTableActionWithConfig(t string, p *Player, cfg TableConfig, password string) TableAction {
	return TableAction{
		TableActionType: Create,
		TableName:       t,
		TableConfig:     cfg,
		PlayerName:      p.GetName(),
		Password:        password,
		player:          p,
	}
}

// StartTableAction starts the table.
func StartTableAction(t string, p *Player) TableAction {
	return TableAction{
		TableActionType: Start,
		TableName:       t,
		PlayerName:      p.GetName(),
		player:          p,
	}
}

// PauseTableAction pauses the table.
func PauseTableAction(t string, p *Player) TableAction {
	return TableAction{
		TableActionType: Pause,
		TableName:       t,
		PlayerName:      p.GetName(),
		player:          p,
	}
}

// UnpauseTableAction unpauses the table.
func UnpauseTableAction(t string, p *Player) TableAction {
	return TableAction{
		TableActionType: Unpause,
		TableName:       t,
		PlayerName:      p.GetName(),
		player:          p,
	}
}

// SetChipCountTableAction sets a player's chip count.
func SetChipCountTableAction(t string, p *Player, playerName string, amount int) TableAction {
	return TableAction{
		TableActionType: SetChipCount,
		TableName:       t,
		PlayerName:      playerName,
		Amount:          amount,
		player:          p,
	}
}

// Serve starts the table server
func (ts *TableServer) Serve() {
	for a := range ts.tableActions {
		var err error
		switch a.TableActionType {
		case Create:
			err = ts.newTable(
				a.TableName,
				a.TableConfig,
				a.player.playerModel.Name,
				a.Password,
			)
		case Stand:
			ts.mutex.Lock()
			t := a.player.GetTable()
			if t == nil {
				err = errors.New("player is not at a table")
			} else if t.IsPlaying() {
				if a.player.playerModel.Standing {
					err = errors.New("player is already standing")
				} else {
					a.player.StandUp()
					a.Enabled = true
					a.Seat = a.player.GetSeat()
					a.PlayerName = a.player.GetName()
				}
			} else {
				err = a.player.StandNow()
				if err == nil {
					a.Seat = a.player.GetSeat()
					a.PlayerName = a.player.GetName()
					t.sendPlayerUpdates(newTableUpdate(a))
				}
			}
			ts.mutex.Unlock()
		case Sit:
			ts.mutex.Lock()
			p := a.player
			table := ts.tables[a.TableName]
			if table == nil {
				err = fmt.Errorf("no table %q", a.TableName)
			} else if p.GetTable() != nil && p.GetTable() != table {
				err = errors.New("player is already at another table")
			} else {
				err = table.table.SitDown(
					a.player.playerModel, a.Seat,
				)
				if err == nil {
					p.mutex.Lock()
					p.table = table
					p.mutex.Unlock()

					table.mutex.Lock()
					table.players[p.playerModel.Name] = p
					delete(table.consecutiveTimeouts, p.playerModel.Name)
					table.mutex.Unlock()

					a.PlayerName = p.playerModel.Name
					a.Amount = p.playerModel.Funds
					table.sendPlayerUpdates(newTableUpdate(a))
				}
			}
			ts.mutex.Unlock()
		case Leave:
			ts.mutex.Lock()
			t := a.player.GetTable()
			err = a.player.Leave()
			if err == nil && t != nil {
				playerName := a.player.GetName()
				var newAdmin string
				t.mutex.Lock()
				delete(t.players, playerName)
				remaining := len(t.players)
				if t.adminName == playerName {
					for nextName := range t.players {
						t.adminName = nextName
						newAdmin = nextName
						break
					}
				}
				t.mutex.Unlock()

				a.player.mutex.Lock()
				a.player.table = nil
				a.player.mutex.Unlock()

				if remaining == 0 && !t.IsPlaying() {
					delete(ts.tables, t.name)
				} else {
					t.sendPlayerUpdates(newTableUpdate(a))
					if newAdmin != "" {
						t.sendPlayerUpdates(newAdminUpdate(newAdmin))
					}
				}
			}
			ts.mutex.Unlock()
		case Join:
			ts.mutex.Lock()
			err = fmt.Errorf("table %q does not exist", a.TableName)
			for _, t := range ts.tables {
				if t.name == a.TableName {
					if !t.checkPassword(a.Password) {
						err = errors.New("incorrect table password")
					} else {
						err = a.player.join(t)
					}
					break
				}
			}
			if err == nil {
				a.player.GetTable().sendPlayerUpdates(newTableUpdate(a))
			}
			ts.mutex.Unlock()
		case Start:
			err = ts.start(a)
		case Pause:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			ts.mutex.Unlock()
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the admin can pause the table")
			} else if !table.IsPlaying() {
				err = errors.New("table is not currently playing")
			} else {
				select {
				case table.pauseChan <- a:
				case <-time.After(200 * time.Millisecond):
					err = errors.New("table cannot be paused right now")
				}
			}
		case Unpause:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			ts.mutex.Unlock()
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the admin can unpause the table")
			} else {
				select {
				case table.unpauseChan <- a:
				case <-time.After(200 * time.Millisecond):
					err = errors.New("table is not paused")
				}
			}
		case SetChipCount:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			if !ok {
				err = fmt.Errorf("table %s not found", a.TableName)
			} else if table.IsPlaying() && !table.isPaused() {
				err = fmt.Errorf("cannot set chip count while table is unpaused")
			} else if table.getAdminName() != a.player.GetName() {
				err = fmt.Errorf("only the admin can set chip counts")
			} else if a.Amount < 0 || a.Amount > 1000000 {
				err = fmt.Errorf("chip count must be between 0 and 1000000")
			} else {
				targetPlayer := table.getPlayerByName(a.PlayerName)
				if targetPlayer == nil || targetPlayer.GetTable() != table {
					err = fmt.Errorf("player %s not found", a.PlayerName)
				} else if setErr := table.table.SetPlayerFunds(a.PlayerName, a.Amount); setErr != nil {
					err = setErr
				} else {
					table.broadcast(newTableUpdate(a))
				}
			}
			ts.mutex.Unlock()
		case Kick:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the table leader can kick players")
			} else if a.PlayerName == "" || a.PlayerName == a.player.GetName() {
				err = errors.New("invalid target player")
			} else {
				target := table.getPlayerByName(a.PlayerName)
				if target == nil || target.GetTable() != table {
					err = fmt.Errorf("player %s not found at table", a.PlayerName)
				} else {
					playing := table.IsPlaying()
					seat, stoodNow, fErr := table.table.ForceStand(a.PlayerName, playing)
					if fErr != nil {
						err = fErr
					} else if playing {
						// If it's currently their turn, fold them immediately so they don't burn the clock.
						select {
						case target.requestChan <- model.RoundAction{ActionType: model.Fold}:
						default:
						}
						table.sendPlayerUpdates(newTableUpdate(a))
					} else {
						if stoodNow && seat >= 0 {
							standAct := TableAction{
								TableActionType: Stand,
								TableName:       table.name,
								PlayerName:      a.PlayerName,
								Seat:            seat,
							}
							table.sendPlayerUpdates(newTableUpdate(standAct))
						}
						_ = target.Leave()
						target.mutex.Lock()
						target.table = nil
						target.mutex.Unlock()
						table.sendPlayerUpdates(newTableUpdate(a))
						table.mutex.Lock()
						delete(table.players, a.PlayerName)
						table.mutex.Unlock()
					}
				}
			}
			ts.mutex.Unlock()
		case TransferAdmin:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the table leader can transfer leadership")
			} else if a.PlayerName == "" || a.PlayerName == a.player.GetName() {
				err = errors.New("select another player to become leader")
			} else {
				target := table.getPlayerByName(a.PlayerName)
				if target == nil || target.GetTable() != table {
					err = fmt.Errorf("player %s is not at this table", a.PlayerName)
				} else {
					table.mutex.Lock()
					table.adminName = a.PlayerName
					table.mutex.Unlock()
					table.sendPlayerUpdates(newAdminUpdate(a.PlayerName))
				}
			}
			ts.mutex.Unlock()
		case UpdateBlinds:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the table leader can change blinds")
			} else if uErr := table.table.UpdateMinBet(a.Amount); uErr != nil {
				err = uErr
			} else {
				table.mutex.Lock()
				table.tableConfig.ModelConfig.MinBet = a.Amount
				table.mutex.Unlock()
				table.sendPlayerUpdates(newTableUpdate(a))
			}
			ts.mutex.Unlock()
		case Rebuy:
			ts.mutex.Lock()
			table := a.player.GetTable()
			if table == nil {
				err = errors.New("you are not at a table")
			} else {
				newFunds, rErr := table.table.RebuyPlayer(a.player.GetName(), table.IsPlaying())
				if rErr != nil {
					err = rErr
				} else {
					chipAct := TableAction{
						TableActionType: SetChipCount,
						TableName:       table.name,
						PlayerName:      a.player.GetName(),
						Amount:          newFunds,
					}
					table.sendPlayerUpdates(newTableUpdate(chipAct))
				}
			}
			ts.mutex.Unlock()
		case CancelStand:
			ts.mutex.Lock()
			t := a.player.GetTable()
			if t == nil {
				err = errors.New("player is not at a table")
			} else {
				a.player.CancelStand()
				t.resetTimeout(a.player.GetName())
				a.Seat = a.player.GetSeat()
				a.PlayerName = a.player.GetName()
				t.sendPlayerUpdates(newTableUpdate(a))
			}
			ts.mutex.Unlock()
		case ToggleRebuy:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the table leader can toggle rebuys")
			} else {
				table.table.SetAllowRebuy(a.Enabled)
				table.mutex.Lock()
				table.tableConfig.ModelConfig.AllowRebuy = a.Enabled
				table.mutex.Unlock()
				table.sendPlayerUpdates(newTableUpdate(a))
			}
			ts.mutex.Unlock()
		case ShowCards:
			ts.mutex.Lock()
			table := a.player.GetTable()
			a.Cards = nil
			if table == nil {
				err = errors.New("you are not at a table")
			} else {
				seat, cards, sErr := table.handleShowCards(a.player)
				if sErr != nil {
					err = sErr
				} else {
					a.TableName = table.name
					a.PlayerName = a.player.GetName()
					a.Seat = seat
					a.Cards = cards
					table.sendPlayerUpdates(newTableUpdate(a))
				}
			}
			ts.mutex.Unlock()
		case UpdateBlindSchedule:
			ts.mutex.Lock()
			table, ok := ts.tables[a.TableName]
			if !ok {
				err = fmt.Errorf("table %q not found", a.TableName)
			} else if table.getAdminName() != a.player.GetName() {
				err = errors.New("only the table leader can change the blind schedule")
			} else if a.Amount < 0 || a.Amount > 120 {
				err = errors.New("blind schedule must be 0 (off) or between 1 and 120 minutes")
			} else {
				table.setBlindIncreaseInterval(time.Duration(a.Amount) * time.Minute)
				table.sendPlayerUpdates(newTableUpdate(a))
			}
			ts.mutex.Unlock()
		case Refresh:
			update, uErr := a.player.NewFullUpdate()
			if uErr != nil {
				err = uErr
			} else {
				select {
				case a.player.TableUpdateChan <- update:
				default:
				}
			}
		}
		a.player.sendTableResponse(TableActionResponse{errorToString(err), a})
	}
}

// GetName get's the player's name.
func (p *Player) GetName() string {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.playerModel.Name
}

// GetSeat get's the player's seat.
func (p *Player) GetSeat() int {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.playerModel.SeatIndex
}

// GetTable get's the player's current table.
func (p *Player) GetTable() *Table {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.table
}

// StandUp from the table
func (p *Player) StandUp() {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	p.playerModel.StandUp()
}

// CancelStand clears a pending stand-up request.
func (p *Player) CancelStand() {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	p.playerModel.CancelStand()
}

// WantsToStandUp returns whether the player wants to stand up.
func (p *Player) WantsToStandUp() bool {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.playerModel.WantToStandUp
}

// StandNow from the table
func (p *Player) StandNow() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.playerModel.StandNow()
}

// Leave the table
func (p *Player) Leave() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	return p.playerModel.Leave()
}

// TableResponseChan provides the player's TableResponseChan
func (p *Player) TableResponseChan() <-chan TableActionResponse {
	return p.tableResponseChan
}

// RoundResponseChan provides the player's RoundResponseChan
func (p *Player) RoundResponseChan() <-chan RoundActionResponse {
	return p.responseChan
}

// GetTableResponse gets a response from the table.
func (p *Player) GetTableResponse() TableActionResponse {
	return <-p.tableResponseChan
}

// SendRoundAction sends a round action to the server.
func (p *Player) SendRoundAction(a model.RoundAction) {
	t := p.GetTable()
	if t == nil || t.isPaused() {
		return
	}
	select {
	case p.requestChan <- a:
	case <-time.After(2 * time.Second):
	}
}

// GetRoundResponse gets a response from the table.
func (p *Player) GetRoundResponse() RoundActionResponse {
	return <-p.responseChan
}

// ClientConnectToPlayer connects a client to the player.
func (p *Player) ClientConnectToPlayer() {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	p.connected = true
}

// ClientDisconnectFromPlayer disconnects a client from the player.
func (p *Player) ClientDisconnectFromPlayer() {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	p.connected = false
}

func (p *Player) join(t *Table) error {
	p.mutex.Lock()
	defer p.mutex.Unlock()
	t.mutex.Lock()
	defer t.mutex.Unlock()
	err := t.table.Join(p.playerModel)
	if err == nil {
		t.players[p.playerModel.Name] = p
		p.table = t
	}
	return err
}

// IsPlaying returns whether the table is playing or not
func (t *Table) IsPlaying() bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.playing
}

func (t *Table) isPaused() bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.paused
}

// Players returns the players at the table
func (t *Table) Players() [model.MaxTableSize]*model.Player {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.Players
}

// Standers returns the standers at the table
func (t *Table) Standers() map[string]*model.Player {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.Standers
}

// Hand returns the table's hand
func (t *Table) Hand() *model.Hand {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.Hand
}

// TableConfig returns the table's config
func (t *Table) TableConfig() TableConfig {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.tableConfig
}

func (t *Table) setActiveTurn(name string, seat int, remaining, elapsed time.Duration, start time.Time) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.activeBetter = name
	t.activeSeat = seat
	t.activeRemaining = remaining
	t.activeElapsed = elapsed
	t.activeStart = start
}

func (t *Table) clearActiveTurn() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.activeBetter = ""
	t.activeSeat = -1
	t.activeRemaining = 0
	t.activeElapsed = 0
	t.activeStart = time.Time{}
}

func (t *Table) clearShowState() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.handHoles = nil
	t.shownSeats = nil
	t.inShowWindow = false
}

func (t *Table) captureActiveHolesForShowWindow() {
	activeBySeat := t.table.ActivePlayerHands()
	players := t.table.GetPlayers()
	holes := make(map[string]seatHole, len(activeBySeat))
	for seat, cards := range activeBySeat {
		if seat >= 0 && seat < len(players) && players[seat] != nil && len(cards) > 0 {
			holes[players[seat].Name] = seatHole{
				Seat:  seat,
				Cards: append([]poker.Card(nil), cards...),
			}
		}
	}
	t.mutex.Lock()
	t.handHoles = holes
	t.mutex.Unlock()
}

func (t *Table) enterShowWindow(winners []model.Winner) {
	t.mutex.Lock()
	t.inShowWindow = true
	for _, w := range winners {
		if len(w.Player.Hole) > 0 {
			if t.shownSeats == nil {
				t.shownSeats = make(map[int][]poker.Card)
			}
			t.shownSeats[w.Player.SeatIndex] = append([]poker.Card(nil), w.Player.Hole...)
		}
	}
	t.mutex.Unlock()
}

func (t *Table) revealedHandsLocked() map[int][]poker.Card {
	var out map[int][]poker.Card
	if t.playing && t.table.BettingDone() {
		for seat, cards := range t.table.AllInPlayerHands() {
			if out == nil {
				out = make(map[int][]poker.Card)
			}
			out[seat] = append([]poker.Card(nil), cards...)
		}
	}
	for seat, cards := range t.shownSeats {
		if len(cards) > 0 {
			if out == nil {
				out = make(map[int][]poker.Card)
			}
			out[seat] = append([]poker.Card(nil), cards...)
		}
	}
	return out
}

func (t *Table) revealedHandsForBroadcast() map[int][]poker.Card {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.revealedHandsLocked()
}

func (t *Table) handleShowCards(p *Player) (int, []poker.Card, error) {
	name := p.GetName()
	seat := p.GetSeat()

	// Case 1: Active player during an all-in runout (including brief pre-showdown pause after river)
	t.mutex.Lock()
	inShowWindow := t.inShowWindow
	t.mutex.Unlock()
	if t.IsPlaying() && t.table.BettingDone() && !inShowWindow {
		allIn := t.table.AllInPlayerHands()
		if _, alreadyAllIn := allIn[seat]; alreadyAllIn {
			return -1, nil, errors.New("your cards are already shown")
		}
		active := t.table.ActivePlayerHands()
		if cards, ok := active[seat]; ok && len(cards) > 0 {
			cardsCopy := append([]poker.Card(nil), cards...)
			t.mutex.Lock()
			if _, alreadyShown := t.shownSeats[seat]; alreadyShown {
				t.mutex.Unlock()
				return -1, nil, errors.New("your cards are already shown")
			}
			if t.shownSeats == nil {
				t.shownSeats = make(map[int][]poker.Card)
			}
			t.shownSeats[seat] = cardsCopy
			t.mutex.Unlock()
			return seat, cardsCopy, nil
		}
	}

	// Case 2: Post-hand show window (e.g., won by fold or lost at showdown and mucked)
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.inShowWindow {
		if sh, ok := t.handHoles[name]; ok && len(sh.Cards) > 0 {
			if _, alreadyShown := t.shownSeats[sh.Seat]; alreadyShown {
				return -1, nil, errors.New("your cards are already shown")
			}
			cardsCopy := append([]poker.Card(nil), sh.Cards...)
			if t.shownSeats == nil {
				t.shownSeats = make(map[int][]poker.Card)
			}
			t.shownSeats[sh.Seat] = cardsCopy
			return sh.Seat, cardsCopy, nil
		}
	}
	return -1, nil, errors.New("you can only show cards during an all-in runout or right after a hand")
}

func (t *Table) recordTimeout(name string) int {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.consecutiveTimeouts == nil {
		t.consecutiveTimeouts = make(map[string]int)
	}
	t.consecutiveTimeouts[name]++
	return t.consecutiveTimeouts[name]
}

func (t *Table) resetTimeout(name string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	delete(t.consecutiveTimeouts, name)
}

func (t *Table) clearAllTimeouts() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.consecutiveTimeouts = make(map[string]int)
}

func (t *Table) startBlindClock() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.tableConfig.BlindIncreaseInterval > 0 {
		t.blindLevel = 1
		t.blindLevelElapsed = 0
		t.blindLevelStart = t.clock.now()
	} else {
		t.blindLevel = 0
		t.blindLevelElapsed = 0
		t.blindLevelStart = time.Time{}
	}
}

func (t *Table) stopBlindClock() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.blindLevel = 0
	t.blindLevelElapsed = 0
	t.blindLevelStart = time.Time{}
}

func (t *Table) setBlindIncreaseInterval(d time.Duration) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.tableConfig.BlindIncreaseInterval = d
	t.blindLevelElapsed = 0
	if d > 0 && t.playing {
		if t.blindLevel == 0 {
			t.blindLevel = 1
		}
		if !t.paused {
			t.blindLevelStart = t.clock.now()
		} else {
			t.blindLevelStart = time.Time{}
		}
	} else {
		t.blindLevel = 0
		t.blindLevelStart = time.Time{}
	}
}

func (t *Table) nextBlindIncreaseInLocked() time.Duration {
	interval := t.tableConfig.BlindIncreaseInterval
	if !t.playing || interval <= 0 {
		return 0
	}
	elapsed := t.blindLevelElapsed
	if !t.paused && !t.blindLevelStart.IsZero() {
		elapsed += t.clock.now().Sub(t.blindLevelStart)
	}
	rem := interval - elapsed
	if rem < 0 {
		return 0
	}
	return rem
}

func (t *Table) blindClockSnapshot() (int, time.Duration) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.blindLevel, t.nextBlindIncreaseInLocked()
}

func (t *Table) maybeEscalateBlinds() (newBB int, level int, nextIn time.Duration, escalated bool) {
	t.mutex.Lock()
	interval := t.tableConfig.BlindIncreaseInterval
	if interval <= 0 {
		t.mutex.Unlock()
		return 0, 0, 0, false
	}
	now := t.clock.now()
	if t.blindLevelStart.IsZero() {
		t.blindLevelStart = now
	}
	if t.blindLevel == 0 {
		t.blindLevel = 1
	}
	elapsed := t.blindLevelElapsed + now.Sub(t.blindLevelStart)
	if elapsed < interval {
		rem := interval - elapsed
		lvl := t.blindLevel
		t.mutex.Unlock()
		return 0, lvl, rem, false
	}
	steps := int(elapsed / interval)
	t.blindLevelElapsed = elapsed - time.Duration(steps)*interval
	t.blindLevelStart = now
	t.blindLevel += steps
	bb := t.tableConfig.ModelConfig.MinBet
	if bb < 2 {
		bb = defaultBigBlind
	}
	for i := 0; i < steps; i++ {
		if bb >= maxBigBlind {
			bb = maxBigBlind
			break
		}
		bb *= 2
		if bb > maxBigBlind {
			bb = maxBigBlind
		}
	}
	if bb%2 != 0 {
		bb++
	}
	t.tableConfig.ModelConfig.MinBet = bb
	level = t.blindLevel
	nextIn = interval - t.blindLevelElapsed
	t.mutex.Unlock()

	_ = t.table.UpdateMinBet(bb)
	return bb, level, nextIn, true
}

// SerializableTable creates a serializable version of the table state for a player, with only the information that player needs.
func (t *Table) SerializableTable(p *Player) SerializableTable {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	elapsed := t.activeElapsed
	if t.activeBetter != "" && !t.paused && !t.activeStart.IsZero() && !t.tableConfig.NoTimer {
		elapsed += t.clock.now().Sub(t.activeStart)
		if t.activeRemaining > 0 && elapsed > t.activeRemaining {
			elapsed = t.activeRemaining
		}
	}
	revealed := t.revealedHandsLocked()
	nextBlindIn := t.nextBlindIncreaseInLocked()
	return SerializableTable{
		Name:                t.name,
		TableConfig:         t.tableConfig,
		AdminName:           t.adminName,
		Table:               t.table.SerializableTable(p.playerModel.Name),
		Playing:             t.playing,
		Paused:              t.paused,
		CurrentBetter:       t.activeBetter,
		CurrentSeat:         t.activeSeat,
		TimeRemaining:       t.activeRemaining,
		TimeElapsed:         elapsed,
		NoTimer:             t.tableConfig.NoTimer,
		RevealedHands:       revealed,
		BlindLevel:          t.blindLevel,
		NextBlindIncreaseIn: nextBlindIn,
	}
}

func (t *Table) sanitizeAction(action model.RoundAction, player *Player) model.RoundAction {
	switch action.ActionType {
	case model.Raise:
		if action.Bet == 0 {
			action.ActionType = model.Check
		} else if action.Bet == t.Hand().Round.CurrentBet {
			action.ActionType = model.Call
		}
		return action
	case model.AllIn:
		action.Bet = player.playerModel.Funds + player.playerModel.BetAmount
	}
	return action
}

// DealerIndex returns the table's dealer index
func (t *Table) DealerIndex() int {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.DealerIndex
}

// PlayerCount returns the count of players sitting at the table
func (t *Table) PlayerCount() int {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	count := 0
	for _, p := range t.table.Players {
		if p != nil {
			count++
		}
	}
	return count
}

// StanderCount gets the count of standers at the table
func (t *Table) StanderCount() int {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return len(t.table.Standers)
}

// Name gets the name of the table
func (t *Table) Name() string {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.name
}

func (t *Table) setPlaying(p bool) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.playing = p
}

func (t *Table) getBoard() []poker.Card {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.Board()
}

func (t *Table) getTimeToBet() time.Duration {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.tableConfig.TimeToBet
}

func (t *Table) isNoTimer() bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.tableConfig.NoTimer
}

func (t *Table) getTimeBetweenHands(finalBetterCount int, winners []model.Winner) time.Duration {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.tableConfig.TimeBetweenHands == 0 {
		return 0
	}
	if len(winners) > 0 && winners[0].Player.Hole == nil {
		return min(t.tableConfig.TimeBetweenHands, foldTimeBetweenHands)
	}
	var totalPot int
	var totalAllInners int
	var payoutCount int
	for _, w := range winners {
		if w.Winnings > 0 {
			payoutCount++
		}
		totalPot += w.Winnings
		if w.Winnings > 0 && w.Player.Funds <= w.Winnings {
			totalAllInners++
		}
	}
	multiplier := 1.0
	// Increase wait time by 20% for every 2 final betters
	multiplier *= max(1.0, math.Pow(1.2, float64(finalBetterCount/2)))
	// Increase wait time by 20% for every DefaultFunds in the pot
	denom := float64(t.tableConfig.ModelConfig.DefaultFunds) / 10.0
	if denom > 0 {
		multiplier *= max(1.0, math.Pow(1.02, float64(totalPot)/denom))
	}
	// Increase wait time by 50% for every all in
	multiplier *= max(1.0, math.Pow(1.5, float64(totalAllInners)))
	dur := time.Duration(float64(t.tableConfig.TimeBetweenHands) * multiplier)
	// Reserve enough time for sequential pot-by-pot payouts (including 2-trip slides on big pots)
	// plus a comfortable read/show-cards pause afterward.
	if payoutCount > 0 {
		minForPayouts := time.Duration(payoutCount)*2100*time.Millisecond + 1800*time.Millisecond
		if dur < minForPayouts {
			dur = minForPayouts
		}
	}
	return min(maxTimeBetweenHands, dur)
}

func (t *Table) getTimeBetweenDeals(allIn bool) time.Duration {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if allIn && t.tableConfig.TimeBetweenDeals > 0 {
		return max(t.tableConfig.TimeBetweenDeals, allInTimeBetweenDeals)
	}
	return t.tableConfig.TimeBetweenDeals
}

func (t *Table) getPreShowdownDelay() time.Duration {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.tableConfig.TimeBetweenDeals <= 0 {
		return 0
	}
	return min(preShowdownDelay, t.tableConfig.TimeBetweenDeals)
}

func (t *Table) getAdminName() string {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.adminName
}

func (t *Table) getPlayerByName(name string) *Player {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.players[name]
}

func (t *Table) snapshotPlayers() []*Player {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	out := make([]*Player, 0, len(t.players))
	for _, p := range t.players {
		out = append(out, p)
	}
	return out
}

func (t *Table) tryStartPlaying() bool {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.playing {
		return false
	}
	t.playing = true
	return true
}

func (ts *TableServer) start(a TableAction) error {
	ts.mutex.Lock()
	table, ok := ts.tables[a.TableName]
	ts.mutex.Unlock()
	if !ok {
		return fmt.Errorf("no such table %q", a.TableName)
	} else if a.player.GetName() != table.getAdminName() {
		return fmt.Errorf("%s is not the admin, %s is", a.player.GetName(), table.getAdminName())
	} else if table.PlayerCount() < 2 {
		return fmt.Errorf("insufficient players")
	} else if !table.tryStartPlaying() {
		return errors.New("table is already playing")
	}
	table.sendPlayerUpdates(newTableUpdate(a))
	go ts.serveTable(table)
	return nil
}

func (t *Table) dealer() string {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.Dealer().Name
}

func (t *Table) bigBlindAmount() int {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.table.Hand.BigBlindAmount()
}

func (ts *TableServer) cleanupEmptyTableIfStopped(t *Table) {
	ts.mutex.Lock()
	defer ts.mutex.Unlock()
	t.mutex.Lock()
	empty := len(t.players) == 0 && !t.playing
	t.mutex.Unlock()
	if empty && ts.tables[t.name] == t {
		delete(ts.tables, t.name)
	}
}

func (ts *TableServer) serveTable(t *Table) error {
	t.clearAllTimeouts()
	t.startBlindClock()
	defer func() {
		t.setPlaying(false)
		t.stopBlindClock()
		t.clearAllTimeouts()
		ts.cleanupEmptyTableIfStopped(t)
	}()
	for {
		t.handlePause()
		if newBB, level, nextIn, escalated := t.maybeEscalateBlinds(); escalated {
			t.sendPlayerUpdates(&PlayerUpdate{
				Type: StateUpdateT,
				StateUpdate: StateUpdate{
					BlindLevel:          level,
					NewBigBlind:         newBB,
					NextBlindIncreaseIn: nextIn,
				},
			})
		}
		if err := t.table.NewHand(); err != nil {
			t.sendPlayerUpdates(newStateUpdate(true, nil))
			t.setPlaying(false)
			log.Print(err)
			return err
		}
		t.clearShowState()
		if err := t.table.StartHand(); err != nil {
			t.sendPlayerUpdates(newStateUpdate(true, nil))
			t.setPlaying(false)
			log.Print(err)
			return err
		}
		log.Println("serveTable: new hand started")
		t.sendNewHandUpdates(t.bigBlindAmount(), t.dealer())
		t.handlePause()
		t.listenForPlayerActions()
		for !t.table.HandDone() {
			t.handlePause()
			t.clock.sleep(t.getTimeBetweenDeals(t.table.BettingDone()))
			t.table.Deal()
			bettingDone := t.table.BettingDone()
			var revealed map[int][]poker.Card
			if bettingDone {
				revealed = t.revealedHandsForBroadcast()
			}
			t.sendPlayerUpdates(newDealUpdate(t.getBoard(), revealed, bettingDone))
			t.listenForPlayerActions()
			if len(t.table.Board()) == 5 {
				t.table.SetHandDone(true)
			}
		}
		if len(t.table.Board()) == 5 && !t.table.Hand.RoundEndedWithFold {
			if d := t.getPreShowdownDelay(); d > 0 {
				t.clock.sleep(d)
			}
		}
		t.captureActiveHolesForShowWindow()
		winners, finalBetterCount, err := t.table.FinishHand()
		if err != nil {
			t.sendPlayerUpdates(newStateUpdate(true, nil))
			t.setPlaying(false)
			log.Println(err)
			return err
		}
		t.enterShowWindow(winners)
		log.Println("serveTable: hand over")
		timeBetweenHands := t.getTimeBetweenHands(finalBetterCount, winners)
		t.sendPlayerUpdates(newHandOverUpdate(winners, timeBetweenHands, t))
		t.clock.sleep(timeBetweenHands)
		t.clearShowState()
		standers := t.table.HandleStanders()
		for _, name := range standers {
			if p := t.getPlayerByName(name); p != nil {
				a := StandTableAction(t.name, p)
				t.sendPlayerUpdates(newTableUpdate(a))
			}
		}
		if len(standers) > 0 {
			t.sendPlayerUpdates(newStateUpdate(false, standers))
		}

	}
}

func (t *Table) handlePause() {
	select {
	case a := <-t.pauseChan:
		t.updatePaused(true, a)
		a = <-t.unpauseChan
		t.updatePaused(false, a)
	default:
	}

}

func (t *Table) updatePaused(p bool, a TableAction) {
	ta := UnpauseTableAction(t.Name(), a.player)
	if p {
		ta = PauseTableAction(t.Name(), a.player)
	}
	t.mutex.Lock()
	t.paused = p
	if p {
		if !t.blindLevelStart.IsZero() {
			t.blindLevelElapsed += t.clock.now().Sub(t.blindLevelStart)
			t.blindLevelStart = time.Time{}
		}
	} else if t.playing && t.tableConfig.BlindIncreaseInterval > 0 {
		t.blindLevelStart = t.clock.now()
	}
	nextBlindIn := t.nextBlindIncreaseInLocked()
	blindLevel := t.blindLevel
	t.mutex.Unlock()
	t.sendPlayerUpdates(
		&PlayerUpdate{
			Type:                TableUpdateT,
			TableAction:         ta,
			BlindLevel:          blindLevel,
			NextBlindIncreaseIn: nextBlindIn,
		})
}

func (t *Table) currentBets() []int {
	players := t.table.GetPlayers()
	out := make([]int, len(players))
	for i, p := range players {
		if p != nil {
			out[i] = p.BetAmount
		}
	}
	return out
}

func (t *Table) currentFunds() []int {
	players := t.table.GetPlayers()
	out := make([]int, len(players))
	for i, p := range players {
		if p != nil {
			out[i] = p.Funds
		}
	}
	return out
}

func (t *Table) sendNewHandUpdates(bb int, d string) {
	players := t.snapshotPlayers()
	bets := t.currentBets()
	funds := t.currentFunds()
	pot := t.Hand().Pot.Clone()
	activeSeats := t.table.ActiveSeats()
	currentBet := t.table.CurrentBet()
	blindLevel, nextBlindIn := t.blindClockSnapshot()
	var wg sync.WaitGroup
	for _, p := range players {
		hole := append([]poker.Card(nil), p.playerModel.Hole...)
		p.sendPlayerUpdate(
			&PlayerUpdate{
				Type:                NewHandUpdateT,
				Hole:                hole,
				BigBlind:            bb,
				BlindLevel:          blindLevel,
				NextBlindIncreaseIn: nextBlindIn,
				Dealer:              d,
				CurrentBet:          currentBet,
				CurrentBets:         bets,
				CurrentFunds:        funds,
				Pot:                 pot.Clone(),
				ActiveSeats:         append([]int(nil), activeSeats...),
			}, t.clock, &wg)
	}
	wg.Wait()
}

func newDealUpdate(board []poker.Card, revealed map[int][]poker.Card, bettingDone bool) *PlayerUpdate {
	return &PlayerUpdate{
		Type:          DealUpdateT,
		Board:         append([]poker.Card(nil), board...),
		RevealedHands: revealed,
		BettingDone:   bettingDone,
	}
}

func (t *Table) newPotUpdate(pot model.Pot) *PlayerUpdate {
	return &PlayerUpdate{
		Type:           PotUpdateT,
		Pot:            pot.Clone(),
		CurrentFunds:   t.currentFunds(),
		UncalledReturn: t.table.LastUncalledReturn(),
	}
}

func newHandOverUpdate(winners []model.Winner, timeBetweenHands time.Duration, t *Table) *PlayerUpdate {
	return &PlayerUpdate{
		Type:             HandOverUpdateT,
		Winners:          winners,
		TimeBetweenHands: timeBetweenHands,
		CurrentFunds:     t.currentFunds(),
	}
}

func newStateUpdate(playStopped bool, nowStanding []string) *PlayerUpdate {
	return &PlayerUpdate{
		Type: StateUpdateT,
		StateUpdate: StateUpdate{
			PlayStopped: playStopped,
			NowStanding: nowStanding,
		},
	}
}

func newAdminUpdate(adminName string) *PlayerUpdate {
	return &PlayerUpdate{
		Type: StateUpdateT,
		StateUpdate: StateUpdate{
			NewAdmin: adminName,
		},
	}
}

// NewFullUpdate creates a FullUpdateT from the player's table
func (p *Player) NewFullUpdate() (*PlayerUpdate, error) {
	p.mutex.Lock()
	t := p.table
	name := p.playerModel.Name
	p.mutex.Unlock()
	if t == nil {
		return nil, fmt.Errorf("%s is not at a table", name)
	}
	return &PlayerUpdate{
		Type:  FullUpdateT,
		Table: t.SerializableTable(p),
	}, nil
}

func newTableUpdate(a TableAction) *PlayerUpdate {
	return &PlayerUpdate{
		Type:        TableUpdateT,
		TableAction: a,
	}
}

func newBetUpdate(p *Player, timeRemaining time.Duration, timeElapsed time.Duration, currentBet int, noTimer bool) *PlayerUpdate {
	return &PlayerUpdate{
		Type:          BetUpdateT,
		CurrentBetter: p.GetName(),
		CurrentSeat:   p.GetSeat(),
		CurrentBet:    currentBet,
		TimeRemaining: timeRemaining,
		TimeElapsed:   timeElapsed,
		NoTimer:       noTimer,
	}
}

func (t *Table) newRoundUpdate(a model.RoundAction, p *model.Player, roundDone, roundEndedWithFold, handDone bool) *PlayerUpdate {
	var revealed map[int][]poker.Card
	bettingDone := false
	if roundDone && !roundEndedWithFold && t.table.BettingDone() {
		bettingDone = true
		revealed = t.revealedHandsForBroadcast()
	}
	return &PlayerUpdate{
		Type:               RoundUpdateT,
		RoundAction:        a,
		CurrentBetter:      p.Name,
		CurrentSeat:        p.SeatIndex,
		CurrentBet:         t.table.CurrentBet(),
		CurrentBets:        t.currentBets(),
		CurrentFunds:       t.currentFunds(),
		Pot:                t.Hand().Pot.Clone(),
		RoundDone:          roundDone,
		RoundEndedWithFold: roundEndedWithFold,
		HandDone:           handDone,
		BettingDone:        bettingDone,
		RevealedHands:      revealed,
	}
}

func errorToString(e error) string {
	if e == nil {
		return ""
	}
	return e.Error()
}

func (t *Table) listenForPlayerActions() {
	for !t.table.RoundDone() && !t.table.HandDone() {
		success := false
		player := t.table.CurrentBetter()
		timeRemaining := t.getTimeToBet()
		var elapsedTime time.Duration
		for !success {
			client := t.getPlayerByName(player.Name)
			if client == nil {
				_ = t.table.HandlePlayerAction(player, model.RoundAction{ActionType: model.Fold}, false)
				t.sendPlayerUpdates(t.newRoundUpdate(model.RoundAction{ActionType: model.Fold}, player, t.table.RoundDone(), t.table.Hand.RoundEndedWithFold, t.table.Hand.HandDone))
				break
			}
			a, elapsed, timedOut := getPlayerAction(timeRemaining, elapsedTime, client, t)
			err := t.table.HandlePlayerAction(player, a, false)
			elapsedTime = elapsed
			if err == nil {
				t.sendPlayerUpdates(t.newRoundUpdate(a, player, t.table.RoundDone(), t.table.Hand.RoundEndedWithFold, t.table.Hand.HandDone))
				if timedOut {
					if t.recordTimeout(player.Name) >= maxConsecutiveTimeouts {
						t.resetTimeout(player.Name)
						client.StandUp()
						t.sendPlayerUpdates(&PlayerUpdate{
							Type: StateUpdateT,
							StateUpdate: StateUpdate{
								AutoStood:     player.Name,
								AutoStoodSeat: player.SeatIndex,
							},
						})
					}
				} else {
					t.resetTimeout(player.Name)
				}
				success = true
			} else {
				log.Println(err)
			}
			client.sendRoundResponse(RoundActionResponse{errorToString(err)})
		}
	}
	log.Println("Round of betting is done")
	t.table.FinishRound()
	t.sendPlayerUpdates(t.newPotUpdate(t.Hand().Pot))
	t.table.SetRoundDone(true)
}

func (t *Table) broadcast(update *PlayerUpdate) {
	players := t.snapshotPlayers()
	for _, p := range players {
		select {
		case p.TableUpdateChan <- update:
		case <-t.clock.after(1 * time.Second):
			// Log the error and continue to the next player.
			// This prevents a slow client from blocking the entire table.
			log.Printf("Warning: player %s update channel is full. Discarding update.", p.GetName())
		}
	}
}

func (t *Table) sendPlayerUpdates(u *PlayerUpdate) {
	players := t.snapshotPlayers()
	var wg sync.WaitGroup
	for _, p := range players {
		p.sendPlayerUpdate(u, t.clock, &wg)
	}
	wg.Wait()
}

func (p *Player) sendPlayerUpdate(u *PlayerUpdate, c clock, wg *sync.WaitGroup) {
	wg.Add(1)
	go func(p *Player) {
		defer wg.Done()
		select {
		case p.TableUpdateChan <- u:
		case <-c.after(500 * time.Millisecond):
			log.Printf("time out sending %v to %s's tableUpdateChan", u.Type, p.GetName())
		}
	}(p)
}

// Returns the selected player action, elapsed time (not counting any pause), and whether the turn timed out.
func getPlayerAction(timeRemaining, elapsedTime time.Duration, player *Player, t *Table) (model.RoundAction, time.Duration, bool) {
	log.Println("Waiting for action from", player.GetName())
	defer t.clearActiveTurn()
	action := model.RoundAction{ActionType: model.Fold}
	noTimer := t.isNoTimer()
	n := t.clock.now()
	for {
		var afterChan <-chan time.Time
		if !noTimer {
			afterChan = t.clock.after(timeRemaining - elapsedTime)
		}
		t.setActiveTurn(player.GetName(), player.GetSeat(), timeRemaining, elapsedTime, n)
		t.sendPlayerUpdates(newBetUpdate(player, timeRemaining, elapsedTime, t.table.CurrentBet(), noTimer))
		select {
		case a := <-t.pauseChan:
			elapsedTime += t.clock.now().Sub(n)
			t.setActiveTurn(player.GetName(), player.GetSeat(), timeRemaining, elapsedTime, time.Time{})
			t.updatePaused(true, a)
			a = <-t.unpauseChan
			t.updatePaused(false, a)
			n = t.clock.now()
		case action = <-player.requestChan:
			action = t.sanitizeAction(action, player)
			return action, elapsedTime + t.clock.now().Sub(n), false
		case <-afterChan:
			log.Println(player.GetName(), "timed out, folding")
			return action, timeRemaining, true
		}
	}
}

func (u *PlayerUpdate) String() string {
	var out string
	out += fmt.Sprintf("%s: ", u.Type)
	switch u.Type {
	case DealUpdateT:
		out += fmt.Sprint(u.Board)
	case FullUpdateT:
	case RoundUpdateT:
		out += fmt.Sprintf("%s did %v\n", u.CurrentBetter, u.RoundAction)
	case StateUpdateT:
		out += fmt.Sprintf("%+v\n", u.StateUpdate)
	case TableUpdateT:
		out += fmt.Sprintf("%+v\n", u.TableAction)
	case NewHandUpdateT:
		out += fmt.Sprintf("hole: %v, dealer: %s, big blind: %d\n", u.Hole, u.Dealer, u.BigBlind)
	case HandOverUpdateT:
		out += fmt.Sprintf("%+v\n", u.Winners)
	case BetUpdateT:
		out += fmt.Sprintf("%v\n", u.Type)
	default:
		return "Unknown"
	}
	return out
}

func (u PlayerUpdateType) String() string {
	switch u {
	case DealUpdateT:
		return "DealUpdateT"
	case FullUpdateT:
		return "FullUpdateT"
	case RoundUpdateT:
		return "RoundUpdateT"
	case StateUpdateT:
		return "StateUpdateT"
	case TableUpdateT:
		return "TableUpdateT"
	case NewHandUpdateT:
		return "NewHandUpdateT"
	case BetUpdateT:
		return "BetUpdateT"
	case HandOverUpdateT:
		return "HandOverUpdateT"
	case PotUpdateT:
		return "PotUpdateT"
	default:
		return "Unknown"
	}
}

func (t TableActionType) String() string {
	switch t {
	case Stand:
		return "Stand"
	case Sit:
		return "Sit"
	case Leave:
		return "Leave"
	case Join:
		return "Join"
	case Create:
		return "Create"
	case Start:
		return "Start"
	case Pause:
		return "Pause"
	case Unpause:
		return "Unpause"
	case Refresh:
		return "Refresh"
	case SetChipCount:
		return "SetChipCount"
	case Kick:
		return "Kick"
	case TransferAdmin:
		return "TransferAdmin"
	case UpdateBlinds:
		return "UpdateBlinds"
	case Rebuy:
		return "Rebuy"
	case CancelStand:
		return "CancelStand"
	case ToggleRebuy:
		return "ToggleRebuy"
	case ShowCards:
		return "ShowCards"
	case UpdateBlindSchedule:
		return "UpdateBlindSchedule"
	default:
		return "Unknown"
	}
}
