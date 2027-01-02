//go:build wasm && js && webclient

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/cookiejar"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall/js"
	"time"

	"github.com/chehsunliu/poker"

	model "github.com/ekotlikoff/gopoker/internal/model/table"
	tableserver "github.com/ekotlikoff/gopoker/internal/server/backend"
	gateway "github.com/ekotlikoff/gopoker/internal/server/frontend"
)

// Looks like our poker library doesn't define consts for these.
const (
	spade   int32 = 1
	heart   int32 = 2
	diamond int32 = 4
	club    int32 = 8
)

var (
	prettySuits = map[int32]string{
		1: "\u2660", // spades
		2: "\u2764", // hearts
		4: "\u2666", // diamonds
		8: "\u2663", // clubs
	}
	strRanks = "23456789TJQKA"
)

type playerFundEntry struct {
	Name  string
	Funds int
}

type Client struct {
	document           js.Value
	client             *http.Client
	conn               js.Value // WebSocket connection
	player             *model.Player
	table              tableserver.SerializableTable
	tables             []model.TableSummary
	sitting            bool
	pendingStand       bool
	boardCount         int
	bigBlind           int
	defaultFunds       int
	currentBet         int
	potTotal           int
	currentBets        [model.MaxTableSize]int
	currentFunds       [model.MaxTableSize]int
	myFunds            int
	activeSeats        map[int]bool
	revealedSeats      map[int]bool
	checkCallAction    model.ActionType
	minRaiseTo         int
	maxBet             int
	pendingInviteTable string
	pendingJoinTable   string
	actionLog          []string
	loginButton        js.Value
	createTableButton  js.Value
	leaveTableButton   js.Value
	standButton        js.Value
	cancelStandButton  js.Value
	startGameButton    js.Value
	pauseGameButton    js.Value
	unpauseGameButton  js.Value
	hostControlsButton js.Value
	rebuyButton        js.Value
	copyInviteButton   js.Value
	checkCallButton    js.Value
	betButton          js.Value
	foldButton         js.Value
	allInButton        js.Value
	showCardsButton    js.Value
	muteSoundButton    js.Value
	audioCtx           js.Value
	noiseBuf           js.Value
	soundMuted         bool
	urgentTickPlayed   bool
	handGen               int
	sweepGen              int
	betAnimGen            [model.MaxTableSize]int
	fundsRev              [model.MaxTableSize]int
	sweepingToPot         bool
	pendingPot            *model.Pot
	pendingPotFunds       []int
	pendingUncalled       *model.UncalledReturn
	tableScale            float64
	renderedPotAmounts    []int
	renderedPotTableTotal int
	betSlider          js.Value
	betInput           js.Value
	betTimer           js.Value
	betTimeRemaining   time.Duration
	betTimeElapsed     time.Duration
	betTimeLastUpdate  time.Time
	blindLevel         int
	blindNextIn        time.Duration
	blindTimerLastSync time.Time
	blindTimer         js.Value
	chipCountModal     js.Value
	passwordModal      js.Value
	hostControlsModal  js.Value
	lobbyPollTimer     js.Value
	inLobby            bool
	logUserToggled     bool
	mutex              sync.Mutex
}

func main() {
	done := make(chan struct{})
	c := makeClient()
	c.initLobby()
	<-done
}

func makeClient() *Client {
	jar, _ := cookiejar.New(&cookiejar.Options{})
	d := js.Global().Get("document")
	return &Client{
		document:           d,
		client:             &http.Client{Jar: jar},
		activeSeats:        make(map[int]bool),
		revealedSeats:      make(map[int]bool),
		loginButton:        d.Call("getElementById", "login_button"),
		createTableButton:  d.Call("getElementById", "create_table_button"),
		leaveTableButton:   d.Call("getElementById", "leave_table_button"),
		standButton:        d.Call("getElementById", "stand_button"),
		cancelStandButton:  d.Call("getElementById", "cancel_stand_button"),
		startGameButton:    d.Call("getElementById", "start_game_button"),
		pauseGameButton:    d.Call("getElementById", "pause_game_button"),
		unpauseGameButton:  d.Call("getElementById", "unpause_game_button"),
		hostControlsButton: d.Call("getElementById", "host_controls_button"),
		rebuyButton:        d.Call("getElementById", "rebuy_button"),
		copyInviteButton:   d.Call("getElementById", "copy_invite_button"),
		checkCallButton:    d.Call("getElementById", "check_call_button"),
		betButton:          d.Call("getElementById", "bet_button"),
		foldButton:         d.Call("getElementById", "fold_button"),
		allInButton:        d.Call("getElementById", "all_in_button"),
		showCardsButton:    d.Call("getElementById", "show_cards_button"),
		muteSoundButton:    d.Call("getElementById", "mute_sound_button"),
		betSlider:          d.Call("getElementById", "bet_slider"),
		betInput:           d.Call("getElementById", "current_bet_amount"),
		chipCountModal:     d.Call("getElementById", "chip_count_modal"),
		passwordModal:      d.Call("getElementById", "password_modal"),
		hostControlsModal:  d.Call("getElementById", "host_controls_modal"),
	}
}

func (c *Client) initLobby() {
	c.initSound()
	c.pendingInviteTable = c.readInviteParam()
	if c.pendingInviteTable != "" {
		banner := c.document.Call("getElementById", "invite_banner")
		if !banner.IsNull() && !banner.IsUndefined() {
			banner.Set("textContent", fmt.Sprintf("You were invited to table %q. Log in to join automatically.", c.pendingInviteTable))
			banner.Get("classList").Call("remove", "hidden")
		}
	}

	go func() {
		loggedIn := c.getSession()
		if loggedIn && c.table.Name != "" {
			c.openTableSocket(c.table.Name)
			return
		}
		c.showLobby()
		c.getTables()
		c.renderTables()
		if loggedIn && c.pendingInviteTable != "" {
			c.tryAutoJoinInvite()
		}
	}()

	c.loginButton.Set("onclick", js.FuncOf(c.login))
	c.createTableButton.Set("onclick", js.FuncOf(c.createTable))
	c.leaveTableButton.Set("onclick", js.FuncOf(c.leaveTable))
	c.standButton.Set("onclick", js.FuncOf(c.stand))
	c.cancelStandButton.Set("onclick", js.FuncOf(c.cancelStand))
	c.startGameButton.Set("onclick", js.FuncOf(c.start))
	c.pauseGameButton.Set("onclick", js.FuncOf(c.pause))
	c.unpauseGameButton.Set("onclick", js.FuncOf(c.unpause))
	c.hostControlsButton.Set("onclick", js.FuncOf(c.openHostControls))
	c.rebuyButton.Set("onclick", js.FuncOf(c.rebuy))
	c.copyInviteButton.Set("onclick", js.FuncOf(c.copyInviteLink))
	c.checkCallButton.Set("onclick", js.FuncOf(c.checkOrCall))
	c.betButton.Set("onclick", js.FuncOf(c.bet))
	c.foldButton.Set("onclick", js.FuncOf(c.fold))
	c.allInButton.Set("onclick", js.FuncOf(c.allIn))
	c.showCardsButton.Set("onclick", js.FuncOf(c.showCards))
	if !c.muteSoundButton.IsNull() && !c.muteSoundButton.IsUndefined() {
		c.muteSoundButton.Set("onclick", js.FuncOf(c.toggleMute))
	}

	c.betSlider.Set("oninput", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		val, err := strconv.Atoi(c.betSlider.Get("value").String())
		if err == nil {
			c.betInput.Set("value", val)
			c.syncBetButtonLabel(val)
		}
		return nil
	}))
	c.betInput.Set("oninput", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		val, err := strconv.Atoi(c.betInput.Get("value").String())
		if err == nil {
			c.betSlider.Set("value", clampInt(val, c.minRaiseTo, c.maxBet))
			c.syncBetButtonLabel(val)
		}
		return nil
	}))

	c.document.Call("getElementById", "preset_min").Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.setBetSizingValue(c.minRaiseTo)
		return nil
	}))
	c.document.Call("getElementById", "preset_half_pot").Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.setBetSizingValue(c.computePotPreset(0.5))
		return nil
	}))
	c.document.Call("getElementById", "preset_pot").Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.setBetSizingValue(c.computePotPreset(1.0))
		return nil
	}))

	// Password modal buttons
	c.document.Call("getElementById", "password_modal_close").Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.hidePasswordModal()
		return nil
	}))
	c.document.Call("getElementById", "join_password_submit").Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		pw := c.document.Call("getElementById", "join_password_input").Get("value").String()
		c.joinTableWithPassword(c.pendingJoinTable, pw)
		return nil
	}))

	// Host controls modal buttons
	c.document.Call("getElementById", "host_controls_close").Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.hideHostControls()
		return nil
	}))
	c.document.Call("getElementById", "host_allow_rebuy_checkbox").Set("onchange", js.FuncOf(c.submitToggleRebuy))
	c.document.Call("getElementById", "host_chips_select").Set("onchange", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.syncHostChipsInputForSelected()
		return nil
	}))
	c.document.Call("getElementById", "host_set_chips_button").Set("onclick", js.FuncOf(c.submitHostSetChips))
	c.document.Call("getElementById", "host_update_blinds_button").Set("onclick", js.FuncOf(c.submitUpdateBlinds))
	schedBtn := c.document.Call("getElementById", "host_update_schedule_button")
	if !schedBtn.IsNull() && !schedBtn.IsUndefined() {
		schedBtn.Set("onclick", js.FuncOf(c.submitUpdateBlindSchedule))
	}
	c.document.Call("getElementById", "host_transfer_button").Set("onclick", js.FuncOf(c.submitTransferAdmin))
	c.document.Call("getElementById", "host_kick_button").Set("onclick", js.FuncOf(c.submitKickPlayer))
	copyCSVBtn := c.document.Call("getElementById", "host_copy_csv_button")
	if !copyCSVBtn.IsNull() && !copyCSVBtn.IsUndefined() {
		copyCSVBtn.Set("onclick", js.FuncOf(c.copyChipCountsCSV))
	}

	// Lobby manual refresh & Activity Log drawer toggles
	refreshBtn := c.document.Call("getElementById", "refresh_tables_button")
	if !refreshBtn.IsNull() && !refreshBtn.IsUndefined() {
		refreshBtn.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			go c.refreshLobbyTables()
			return nil
		}))
	}
	toggleLogBtn := c.document.Call("getElementById", "toggle_log_button")
	if !toggleLogBtn.IsNull() && !toggleLogBtn.IsUndefined() {
		toggleLogBtn.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			c.toggleActionLog()
			return nil
		}))
	}
	closeLogBtn := c.document.Call("getElementById", "close_log_button")
	if !closeLogBtn.IsNull() && !closeLogBtn.IsUndefined() {
		closeLogBtn.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			c.setActionLogVisible(false, true)
			return nil
		}))
	}

	wasWide := js.Global().Get("innerWidth").Float() >= 1024
	js.Global().Call("addEventListener", "resize", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.scaleTableToViewport()
		isWide := js.Global().Get("innerWidth").Float() >= 1024
		if isWide != wasWide {
			wasWide = isWide
			c.logUserToggled = false
			c.applyResponsiveLogDefault()
		} else if !c.logUserToggled {
			c.applyResponsiveLogDefault()
		}
		return nil
	}))
	c.document.Call("addEventListener", "visibilitychange", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		if !c.document.Get("hidden").Bool() && c.isInLobby() {
			go c.refreshLobbyTables()
		}
		return nil
	}))
}

func (c *Client) readInviteParam() string {
	search := js.Global().Get("location").Get("search").String()
	if search == "" {
		return ""
	}
	params := js.Global().Get("URLSearchParams").New(search)
	val := params.Call("get", "table")
	if val.IsNull() || val.IsUndefined() {
		return ""
	}
	return strings.TrimSpace(val.String())
}

func (c *Client) tryAutoJoinInvite() {
	target := c.pendingInviteTable
	if target == "" {
		return
	}
	for _, t := range c.tables {
		if t.Name == target {
			if t.HasPassword {
				c.showPasswordModal(target)
				return
			}
			c.joinTableWithPassword(target, "")
			return
		}
	}
	c.setLobbyError(fmt.Sprintf("Invited table %q was not found.", target))
	c.pendingInviteTable = ""
}

func (c *Client) setLobbyError(msg string) {
	el := c.document.Call("getElementById", "lobby_error")
	if !el.IsNull() && !el.IsUndefined() {
		el.Set("textContent", msg)
	}
}

func (c *Client) login(this js.Value, args []js.Value) interface{} {
	username := strings.TrimSpace(c.document.Call("getElementById", "username_input").Get("value").String())
	if username == "" {
		c.setLobbyError("Please enter a username.")
		return nil
	}
	c.setLobbyError("")

	go func() {
		body, err := c.postJSON("login", map[string]string{"username": username})
		if err != nil {
			log.Println("login failed:", err)
			c.setLobbyError("Login failed: " + err.Error())
			return
		}
		var resp struct {
			Username string `json:"username"`
		}
		if json.Unmarshal(body, &resp) == nil && resp.Username != "" {
			username = resp.Username
		}
		c.player = model.NewPlayer(username)
		c.document.Call("getElementById", "username_input").Set("value", username)
		c.document.Call("getElementById", "username_input").Set("disabled", true)
		c.loginButton.Get("classList").Call("add", "hidden")
		if c.pendingInviteTable != "" {
			c.getTables()
			c.renderTables()
			c.tryAutoJoinInvite()
		}
	}()

	return nil
}

func (c *Client) getSession() bool {
	resp, err := c.client.Get("session")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return false
	}

	var session gateway.SessionResponse
	if err := json.NewDecoder(resp.Body).Decode(&session); err != nil {
		return false
	}

	c.player = model.NewPlayer(session.Credentials.Username)
	c.document.Call("getElementById", "username_input").Set("value", session.Credentials.Username)
	c.document.Call("getElementById", "username_input").Set("disabled", true)
	c.loginButton.Get("classList").Call("add", "hidden")
	if session.AtTable && session.Table.Name != "" {
		c.table = session.Table
	}
	return true
}

func (c *Client) isInLobby() bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.inLobby
}

func (c *Client) refreshLobbyTables() {
	c.getTables()
	c.renderTables()
}

func (c *Client) startLobbyPolling() {
	c.mutex.Lock()
	c.inLobby = true
	if !c.lobbyPollTimer.IsUndefined() && !c.lobbyPollTimer.IsNull() {
		js.Global().Call("clearInterval", c.lobbyPollTimer)
	}
	c.lobbyPollTimer = js.Global().Call("setInterval", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		if c.isInLobby() && !c.document.Get("hidden").Bool() {
			go c.refreshLobbyTables()
		}
		return nil
	}), 5000)
	c.mutex.Unlock()
}

func (c *Client) stopLobbyPolling() {
	c.mutex.Lock()
	c.inLobby = false
	if !c.lobbyPollTimer.IsUndefined() && !c.lobbyPollTimer.IsNull() {
		js.Global().Call("clearInterval", c.lobbyPollTimer)
		c.lobbyPollTimer = js.Undefined()
	}
	c.mutex.Unlock()
}

func (c *Client) setActionLogVisible(visible, userTriggered bool) {
	if userTriggered {
		c.logUserToggled = true
	}
	wrap := c.document.Call("getElementById", "action_log_wrap")
	if wrap.IsNull() || wrap.IsUndefined() {
		return
	}
	if visible {
		wrap.Get("classList").Call("remove", "hidden")
	} else {
		wrap.Get("classList").Call("add", "hidden")
	}
}

func (c *Client) toggleActionLog() {
	wrap := c.document.Call("getElementById", "action_log_wrap")
	if wrap.IsNull() || wrap.IsUndefined() {
		return
	}
	isHidden := wrap.Get("classList").Call("contains", "hidden").Bool()
	c.setActionLogVisible(isHidden, true)
}

func (c *Client) applyResponsiveLogDefault() {
	winW := js.Global().Get("innerWidth").Float()
	c.setActionLogVisible(winW >= 1024, false)
}

func (c *Client) scaleTableToViewport() {
	scaleBox := c.document.Call("getElementById", "table_scale_box")
	container := c.document.Call("getElementById", "poker_table_container")
	if scaleBox.IsNull() || scaleBox.IsUndefined() || container.IsNull() || container.IsUndefined() {
		return
	}
	const baseW = 740.0
	const baseH = 460.0
	winW := js.Global().Get("innerWidth").Float()
	winH := js.Global().Get("innerHeight").Float()
	if winW <= 0 || winH <= 0 {
		return
	}

	topH := 56.0
	topBar := c.document.Call("getElementById", "table_top_bar")
	if !topBar.IsNull() && !topBar.IsUndefined() {
		if h := topBar.Call("getBoundingClientRect").Get("height").Float(); h > 0 {
			topH = h
		}
	}
	bottomReserve := 112.0
	if winW <= 720 {
		bottomReserve = 140.0
	}
	availW := winW - 16.0
	availH := winH - topH - bottomReserve
	if availH < 200 {
		availH = 200
	}

	scale := availW / baseW
	if hScale := availH / baseH; hScale < scale {
		scale = hScale
	}
	if scale > 1.0 {
		scale = 1.0
	}
	if scale < 0.42 {
		scale = 0.42
	}

	c.tableScale = scale
	scaleBox.Get("style").Set("width", fmt.Sprintf("%.1fpx", baseW*scale))
	scaleBox.Get("style").Set("height", fmt.Sprintf("%.1fpx", baseH*scale))
	container.Get("style").Set("transform", fmt.Sprintf("scale(%.4f)", scale))
}

func (c *Client) showLobby() {
	c.document.Call("getElementById", "lobby_page").Set("className", "")
	c.document.Call("getElementById", "table_page").Set("className", "hidden")
	c.hideHostControls()
	c.hideChipCountModal()
	c.startLobbyPolling()
}

func (c *Client) showTable() {
	c.stopLobbyPolling()
	c.document.Call("getElementById", "lobby_page").Set("className", "hidden")
	c.document.Call("getElementById", "table_page").Set("className", "")
	c.logUserToggled = false
	c.applyResponsiveLogDefault()
	c.scaleTableToViewport()
}

func (c *Client) getTables() {
	resp, err := c.client.Get("tables")
	if err != nil {
		return
	}
	defer resp.Body.Close()

	var tables []model.TableSummary
	if err := json.NewDecoder(resp.Body).Decode(&tables); err != nil {
		return
	}
	sort.Slice(tables, func(i, j int) bool {
		return tables[i].Name < tables[j].Name
	})
	c.tables = tables
}

func (c *Client) renderTables() {
	tablesList := c.document.Call("getElementById", "tables_list").Get("firstElementChild")
	tablesList.Set("textContent", "")

	if len(c.tables) == 0 {
		li := c.document.Call("createElement", "li")
		li.Set("textContent", "No open tables yet — create one above!")
		tablesList.Call("appendChild", li)
		return
	}

	for _, table := range c.tables {
		t := table
		li := c.document.Call("createElement", "li")
		infoWrap := c.document.Call("createElement", "div")
		infoWrap.Set("className", "table-summary-text")

		titleLine := c.document.Call("createElement", "div")
		lockPrefix := ""
		if t.HasPassword {
			lockPrefix = "🔒 "
		}
		status := "Waiting"
		if t.IsPlaying {
			status = "In Progress"
		}
		titleLine.Set("textContent", fmt.Sprintf("%s%s · %s", lockPrefix, t.Name, status))

		metaLine := c.document.Call("createElement", "span")
		metaLine.Set("className", "table-meta")
		bb := t.BigBlind
		if bb <= 0 {
			bb = 20
		}
		stack := t.StartingChips
		if stack <= 0 {
			stack = 2000
		}
		metaLine.Set("textContent", fmt.Sprintf("Blinds $%d/$%d · Stack $%d · %d/%d seated",
			bb/2, bb, stack, t.PlayerCount, model.MaxTableSize))

		infoWrap.Call("appendChild", titleLine)
		infoWrap.Call("appendChild", metaLine)

		button := c.document.Call("createElement", "button")
		button.Set("textContent", "Join")
		button.Set("className", "join_table_button secondary-btn")
		button.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			if c.player == nil {
				c.setLobbyError("Please enter a username and log in first.")
				return nil
			}
			if t.HasPassword {
				c.showPasswordModal(t.Name)
			} else {
				c.joinTableWithPassword(t.Name, "")
			}
			return nil
		}))
		li.Call("appendChild", infoWrap)
		li.Call("appendChild", button)
		tablesList.Call("appendChild", li)
	}
}

func (c *Client) createTable(this js.Value, args []js.Value) interface{} {
	tableName := strings.TrimSpace(c.document.Call("getElementById", "new_table_name_input").Get("value").String())
	if tableName == "" {
		c.setLobbyError("Please enter a table name.")
		return nil
	}
	bb, _ := strconv.Atoi(c.document.Call("getElementById", "big_blind_input").Get("value").String())
	stack, _ := strconv.Atoi(c.document.Call("getElementById", "starting_chips_input").Get("value").String())
	timerSecs, _ := strconv.Atoi(c.document.Call("getElementById", "turn_timer_select").Get("value").String())
	blindMins := 0
	if sel := c.document.Call("getElementById", "blind_increase_select"); !sel.IsNull() && !sel.IsUndefined() {
		blindMins, _ = strconv.Atoi(sel.Get("value").String())
	}
	password := c.document.Call("getElementById", "table_password_input").Get("value").String()
	allowRebuy := c.document.Call("getElementById", "allow_rebuy_checkbox").Get("checked").Bool()
	c.setLobbyError("")

	go func() {
		payload := map[string]interface{}{
			"name":                   tableName,
			"big_blind":              bb,
			"starting_chips":         stack,
			"time_to_bet_seconds":    timerSecs,
			"blind_increase_minutes": blindMins,
			"allow_rebuy":            allowRebuy,
			"password":               password,
		}
		if _, err := c.postJSON("tables", payload); err != nil {
			log.Println("Failed to create a table:", err)
			c.setLobbyError("Could not create table: " + err.Error())
			return
		}
		c.document.Call("getElementById", "new_table_name_input").Set("value", "")
		c.document.Call("getElementById", "table_password_input").Set("value", "")
		c.openTableSocket(tableName)
	}()

	return nil
}

func (c *Client) showPasswordModal(tableName string) {
	c.pendingJoinTable = tableName
	c.document.Call("getElementById", "password_modal_table_name").Set("textContent", tableName)
	pwInput := c.document.Call("getElementById", "join_password_input")
	pwInput.Set("value", "")
	c.document.Call("getElementById", "join_password_error").Set("textContent", "")
	c.passwordModal.Get("classList").Call("remove", "hidden")
	pwInput.Call("focus")
}

func (c *Client) hidePasswordModal() {
	c.passwordModal.Get("classList").Call("add", "hidden")
	c.document.Call("getElementById", "join_password_input").Set("value", "")
	c.document.Call("getElementById", "join_password_error").Set("textContent", "")
	c.pendingJoinTable = ""
}

func (c *Client) joinTableWithPassword(tableName, password string) {
	if tableName == "" {
		return
	}
	go func() {
		_, err := c.postJSON("tables/join", map[string]string{
			"name":     tableName,
			"password": password,
		})
		if err != nil {
			if !c.passwordModal.Get("classList").Call("contains", "hidden").Bool() {
				c.document.Call("getElementById", "join_password_error").Set("textContent", err.Error())
			} else if strings.Contains(strings.ToLower(err.Error()), "password") {
				c.showPasswordModal(tableName)
			} else {
				c.setLobbyError("Could not join table: " + err.Error())
			}
			return
		}
		c.hidePasswordModal()
		c.pendingInviteTable = ""
		banner := c.document.Call("getElementById", "invite_banner")
		if !banner.IsNull() && !banner.IsUndefined() {
			banner.Get("classList").Call("add", "hidden")
		}
		c.openTableSocket(tableName)
	}()
}

func (c *Client) postJSON(endpoint string, data interface{}) ([]byte, error) {
	jsonBytes, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}

	resp, err := c.client.Post(endpoint, "application/json", bytes.NewBuffer(jsonBytes))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(buf.String())
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return buf.Bytes(), nil
}

func (c *Client) openTableSocket(tableName string) {
	c.actionLog = nil
	actionLog := c.document.Call("getElementById", "action_log")
	if !actionLog.IsNull() && !actionLog.IsUndefined() {
		actionLog.Set("textContent", "")
	}
	c.showTable()
	c.connect(tableName)
}

func (c *Client) connect(tableName string) {
	protocol := "ws"
	if js.Global().Get("location").Get("protocol").String() == "https:" {
		protocol = "wss"
	}
	host := js.Global().Get("location").Get("host").String()
	pathname := js.Global().Get("location").Get("pathname").String()
	if !strings.HasSuffix(pathname, "/") {
		pathname += "/"
	}
	encodedTable := js.Global().Call("encodeURIComponent", tableName).String()

	ws := js.Global().Get("WebSocket").New(protocol + "://" + host + pathname + "ws?table=" + encodedTable)
	c.conn = ws
	if ws.IsUndefined() {
		log.Println("Websocket connection is undefined.")
		c.showLobby()
		return
	}

	ws.Set("onopen", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		return nil
	}))
	ws.Set("onmessage", js.FuncOf(c.onMessage))
	ws.Set("onclose", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		if !c.conn.Equal(ws) {
			return nil
		}
		code := 0
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			code = args[0].Get("code").Int()
		}
		log.Println("Websocket connection closed, code:", code)
		c.clearBetTimerLoop()
		c.stopBlindTimer()
		c.showLobby()
		if code == 4001 {
			c.setLobbyError("Disconnected: this poker table was opened in another browser tab. Click Join to take control back here.")
		}
		go func() {
			c.getTables()
			c.renderTables()
		}()
		return nil
	}))
}

func (c *Client) logAction(message string) {
	c.actionLog = append(c.actionLog, message)
	if len(c.actionLog) > 50 {
		c.actionLog = c.actionLog[len(c.actionLog)-50:]
	}
	actionLog := c.document.Call("getElementById", "action_log")
	actionLog.Set("textContent", "")
	for _, entry := range c.actionLog {
		line := c.document.Call("createElement", "div")
		line.Set("textContent", entry)
		actionLog.Call("appendChild", line)
	}
	actionLog.Set("scrollTop", actionLog.Get("scrollHeight"))
}

func (c *Client) startBetTimer(seat int) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if !c.betTimer.IsUndefined() {
		js.Global().Call("clearInterval", c.betTimer)
	}
	c.urgentTickPlayed = false
	isMyTurn := c.player != nil && c.sitting && c.player.SeatIndex == seat
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seat))
	if seatEl.IsNull() || seatEl.IsUndefined() {
		return
	}
	timerBar := seatEl.Call("querySelector", ".timer-bar")
	timerBar.Get("classList").Call("remove", "hidden", "timer-warn", "timer-urgent")

	applyPct := func(rem, el time.Duration) float64 {
		var pct float64
		if rem > 0 {
			pct = 100 * float64(rem-el) / float64(rem)
		}
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		timerBar.Get("style").Set("width", fmt.Sprintf("%.1f%%", pct))
		cl := timerBar.Get("classList")
		if pct <= 25 {
			cl.Call("remove", "timer-warn")
			cl.Call("add", "timer-urgent")
			if isMyTurn && !c.urgentTickPlayed {
				c.urgentTickPlayed = true
				c.playUrgentTick()
			}
		} else if pct <= 50 {
			cl.Call("remove", "timer-urgent")
			cl.Call("add", "timer-warn")
		} else {
			cl.Call("remove", "timer-warn", "timer-urgent")
		}
		return pct
	}
	applyPct(c.betTimeRemaining, c.betTimeElapsed)

	c.betTimer = js.Global().Call("setInterval", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.mutex.Lock()
		now := time.Now()
		c.betTimeElapsed += now.Sub(c.betTimeLastUpdate)
		c.betTimeLastUpdate = now
		rem := c.betTimeRemaining
		el := c.betTimeElapsed
		timer := c.betTimer
		c.mutex.Unlock()

		if applyPct(rem, el) <= 0 {
			js.Global().Call("clearInterval", timer)
		}
		return nil
	}), 250)
}

func (c *Client) clearBetTimerLoop() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if !c.betTimer.IsUndefined() {
		js.Global().Call("clearInterval", c.betTimer)
	}
}

func (c *Client) stopBetTimer(seat int) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if !c.betTimer.IsUndefined() {
		js.Global().Call("clearInterval", c.betTimer)
	}
	c.betTimeElapsed = 0
	c.urgentTickPlayed = false
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seat))
	if seatEl.IsNull() || seatEl.IsUndefined() {
		return
	}
	timerBar := seatEl.Call("querySelector", ".timer-bar")
	timerBar.Get("style").Set("width", "100%")
	timerBar.Get("classList").Call("remove", "timer-warn", "timer-urgent")
	timerBar.Get("classList").Call("add", "hidden")
}

func (c *Client) stopBlindTimer() {
	c.mutex.Lock()
	if !c.blindTimer.IsUndefined() {
		js.Global().Call("clearInterval", c.blindTimer)
		c.blindTimer = js.Undefined()
	}
	c.blindNextIn = 0
	c.blindLevel = 0
	c.mutex.Unlock()
	badge := c.document.Call("getElementById", "blind_timer_badge")
	if !badge.IsNull() && !badge.IsUndefined() {
		badge.Get("classList").Call("add", "hidden")
		badge.Get("classList").Call("remove", "soon")
		badge.Set("textContent", "")
	}
}

func (c *Client) renderBlindTimerBadge() {
	badge := c.document.Call("getElementById", "blind_timer_badge")
	if badge.IsNull() || badge.IsUndefined() {
		return
	}
	interval := c.table.TableConfig.BlindIncreaseInterval
	if !c.table.Playing || interval <= 0 {
		badge.Get("classList").Call("add", "hidden")
		return
	}
	c.mutex.Lock()
	rem := c.blindNextIn
	if !c.table.Paused && !c.blindTimerLastSync.IsZero() {
		rem -= time.Since(c.blindTimerLastSync)
	}
	c.mutex.Unlock()

	if rem <= 0 {
		badge.Set("textContent", "Blinds ↑ next hand")
		badge.Get("classList").Call("add", "soon")
		badge.Get("classList").Call("remove", "hidden")
		return
	}
	totalSecs := int(rem.Seconds()) + 1
	mins := totalSecs / 60
	secs := totalSecs % 60
	badge.Set("textContent", fmt.Sprintf("⏱ %d:%02d", mins, secs))
	if totalSecs <= 30 {
		badge.Get("classList").Call("add", "soon")
	} else {
		badge.Get("classList").Call("remove", "soon")
	}
	badge.Get("classList").Call("remove", "hidden")
}

func (c *Client) syncBlindTimer(level int, nextIn time.Duration) {
	c.mutex.Lock()
	if !c.blindTimer.IsUndefined() {
		js.Global().Call("clearInterval", c.blindTimer)
		c.blindTimer = js.Undefined()
	}
	c.blindLevel = level
	c.blindNextIn = nextIn
	c.blindTimerLastSync = time.Now()
	interval := c.table.TableConfig.BlindIncreaseInterval
	playing := c.table.Playing
	c.mutex.Unlock()

	c.renderBlindTimerBadge()
	if !playing || interval <= 0 {
		return
	}
	c.mutex.Lock()
	c.blindTimer = js.Global().Call("setInterval", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.renderBlindTimerBadge()
		return nil
	}), 1000)
	c.mutex.Unlock()
}

func (c *Client) setActiveTurn(seat int) {
	c.clearActiveTurn()
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seat))
	if !seatEl.IsNull() && !seatEl.IsUndefined() {
		seatEl.Get("classList").Call("add", "active-turn")
	}
}

func (c *Client) clearActiveTurn() {
	for i := 0; i < model.MaxTableSize; i++ {
		seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		if !seatEl.IsNull() && !seatEl.IsUndefined() {
			seatEl.Get("classList").Call("remove", "active-turn")
		}
	}
}

func (c *Client) clearWinnerHighlights() {
	for i := 0; i < model.MaxTableSize; i++ {
		seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		if !seatEl.IsNull() && !seatEl.IsUndefined() {
			seatEl.Get("classList").Call("remove", "winner-seat")
		}
	}
}

func (c *Client) setSeatActionBadge(seat int, label, styleClass string) {
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seat))
	if seatEl.IsNull() || seatEl.IsUndefined() {
		return
	}
	badge := seatEl.Call("querySelector", ".action-badge")
	if badge.IsNull() || badge.IsUndefined() {
		return
	}
	badge.Set("textContent", label)
	badge.Set("className", "action-badge "+styleClass)
}

func (c *Client) clearActionBadges(keepFoldAndAllIn bool) {
	for i := 0; i < model.MaxTableSize; i++ {
		seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		if seatEl.IsNull() || seatEl.IsUndefined() {
			continue
		}
		badge := seatEl.Call("querySelector", ".action-badge")
		if badge.IsNull() || badge.IsUndefined() {
			continue
		}
		if keepFoldAndAllIn {
			cl := badge.Get("classList")
			if cl.Call("contains", "act-fold").Bool() || cl.Call("contains", "act-allin").Bool() {
				continue
			}
		}
		badge.Set("textContent", "")
		badge.Set("className", "action-badge hidden")
	}
}

func (c *Client) applyUncalledReturnNote(u *model.UncalledReturn) {
	if u == nil || u.Amount <= 0 {
		return
	}
	c.logAction(fmt.Sprintf("Uncalled bet ($%d) returned to %s.", u.Amount, u.PlayerName))
	if u.SeatIndex >= 0 && u.SeatIndex < model.MaxTableSize {
		seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", u.SeatIndex))
		if !seatEl.IsNull() && !seatEl.IsUndefined() {
			badge := seatEl.Call("querySelector", ".action-badge")
			if !badge.IsNull() && !badge.IsUndefined() && badge.Get("classList").Call("contains", "act-allin").Bool() {
				badge.Set("textContent", "")
				badge.Set("className", "action-badge hidden")
			}
		}
	}
}

func (c *Client) setSeatStandingPending(seat int, pending bool) {
	if seat < 0 || seat >= model.MaxTableSize {
		return
	}
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seat))
	if seatEl.IsNull() || seatEl.IsUndefined() {
		return
	}
	badge := seatEl.Call("querySelector", ".standing-badge")
	if badge.IsNull() || badge.IsUndefined() {
		return
	}
	if pending {
		badge.Get("classList").Call("remove", "hidden")
	} else {
		badge.Get("classList").Call("add", "hidden")
	}
}

func (c *Client) onMessage(this js.Value, args []js.Value) interface{} {
	message := args[0].Get("data").String()
	var update gateway.ServerToPlayer
	if err := json.Unmarshal([]byte(message), &update); err != nil {
		log.Println("Error unmarshaling", err)
		return nil
	}

	switch update.Type {
	case gateway.PlayerUpdateT:
		pu := update.PlayerUpdate
		switch pu.Type {
		case tableserver.FullUpdateT:
			c.table = pu.Table
			if c.table.Table.Standers == nil {
				c.table.Table.Standers = make(map[string]*model.Player)
			}
			c.bigBlind = pu.Table.TableConfig.ModelConfig.MinBet
			c.defaultFunds = pu.Table.TableConfig.ModelConfig.DefaultFunds
			c.renderFullTable(pu.Table)
		case tableserver.NewHandUpdateT:
			c.handGen++
			c.sweepGen++
			c.sweepingToPot = false
			c.pendingPot = nil
			c.pendingPotFunds = nil
			c.pendingUncalled = nil
			for i := 0; i < model.MaxTableSize; i++ {
				c.fundsRev[i]++
			}
			c.table.Playing = true
			c.boardCount = 0
			c.setShowCardsVisible(false)
			c.logAction("New hand dealt.")
			c.clearAllSeatCards()
			c.clearActiveTurn()
			c.clearWinnerHighlights()
			c.clearActionBadges(false)
			c.clearAllBetsDOM()
			c.document.Call("getElementById", "community_cards").Set("textContent", "")
			c.document.Call("getElementById", "player_hand").Set("textContent", "")
			c.renderDealer(pu.Dealer)
			c.renderHoleCards(pu.Hole)
			c.playCardDeal()
			c.bigBlind = pu.BigBlind
			if pu.BigBlind > 0 {
				c.table.TableConfig.ModelConfig.MinBet = pu.BigBlind
			}
			c.currentBet = pu.CurrentBet
			c.activeSeats = make(map[int]bool)
			for _, seatIdx := range pu.ActiveSeats {
				c.activeSeats[seatIdx] = true
				c.renderSeatCardBacks(seatIdx)
			}
			c.renderPot(pu.Pot)
			c.renderFunds(pu.CurrentFunds)
			c.renderBets(pu.CurrentBets, true)
			c.refreshLeaderUI()
			c.refreshRebuyButton()
			c.syncBlindTimer(pu.BlindLevel, pu.NextBlindIncreaseIn)
		case tableserver.BetUpdateT:
			c.currentBet = pu.CurrentBet
			c.setActiveTurn(pu.CurrentSeat)
			if !pu.NoTimer {
				c.mutex.Lock()
				c.betTimeRemaining = pu.TimeRemaining
				c.betTimeElapsed = pu.TimeElapsed
				c.betTimeLastUpdate = time.Now()
				c.mutex.Unlock()
				c.startBetTimer(pu.CurrentSeat)
			}
			if c.player != nil && pu.CurrentBetter == c.player.Name {
				c.configureBetControls()
				c.document.Call("getElementById", "player_controls").Get("classList").Call("remove", "hidden")
				c.playTurnChime()
			}
		case tableserver.PotUpdateT:
			if c.sweepingToPot {
				cp := pu.Pot.Clone()
				c.pendingPot = &cp
				if len(pu.CurrentFunds) > 0 {
					c.pendingPotFunds = append([]int(nil), pu.CurrentFunds...)
				}
				if pu.UncalledReturn != nil && pu.UncalledReturn.Amount > 0 {
					uc := *pu.UncalledReturn
					c.pendingUncalled = &uc
				}
			} else if c.hasAnyBetOnFelt() {
				// Blind-only all-in or round completed without a prior sweep: sweep bets first.
				c.sweepingToPot = true
				c.sweepGen++
				mySweepGen := c.sweepGen
				gen := c.handGen
				cp := pu.Pot.Clone()
				c.pendingPot = &cp
				if len(pu.CurrentFunds) > 0 {
					c.pendingPotFunds = append([]int(nil), pu.CurrentFunds...)
				}
				if pu.UncalledReturn != nil && pu.UncalledReturn.Amount > 0 {
					uc := *pu.UncalledReturn
					c.pendingUncalled = &uc
				}
				c.flyAllBetsToPot(gen, func() {
					if c.handGen != gen || c.sweepGen != mySweepGen {
						return
					}
					c.sweepingToPot = false
					if len(c.pendingPotFunds) > 0 {
						c.renderFunds(c.pendingPotFunds)
						c.pendingPotFunds = nil
					}
					if c.pendingPot != nil {
						c.renderPot(*c.pendingPot)
						c.pendingPot = nil
					}
				})
			} else {
				if pu.UncalledReturn != nil && pu.UncalledReturn.Amount > 0 {
					c.applyUncalledReturnNote(pu.UncalledReturn)
				}
				if len(pu.CurrentFunds) > 0 {
					c.renderFunds(pu.CurrentFunds)
				}
				c.renderPot(pu.Pot)
			}
		case tableserver.TableUpdateT:
			c.handleTableUpdate(pu.TableAction)
			if pu.TableAction.TableActionType == tableserver.Pause || pu.TableAction.TableActionType == tableserver.Unpause {
				c.syncBlindTimer(pu.BlindLevel, pu.NextBlindIncreaseIn)
			}
		case tableserver.StateUpdateT:
			c.handleStateUpdate(pu.StateUpdate)
		case tableserver.RoundUpdateT:
			prevStreetBet := c.currentBet
			prevSeatBet := 0
			if pu.CurrentSeat >= 0 && pu.CurrentSeat < model.MaxTableSize {
				prevSeatBet = c.currentBets[pu.CurrentSeat]
			}
			newSeatBet := prevSeatBet
			if pu.CurrentSeat >= 0 && pu.CurrentSeat < len(pu.CurrentBets) {
				newSeatBet = pu.CurrentBets[pu.CurrentSeat]
			}
			c.stopBetTimer(pu.CurrentSeat)
			c.clearActiveTurn()
			c.currentBet = pu.CurrentBet
			action := pu.RoundAction
			switch action.ActionType {
			case model.Fold:
				c.logAction(fmt.Sprintf("%s folds.", pu.CurrentBetter))
				delete(c.activeSeats, pu.CurrentSeat)
				c.setSeatFolded(pu.CurrentSeat, true)
				c.setSeatActionBadge(pu.CurrentSeat, "Fold", "act-fold")
				c.flyBetSeatToPot(pu.CurrentSeat)
				if c.player != nil && pu.CurrentBetter == c.player.Name {
					c.document.Call("getElementById", "player_hand").Set("textContent", "")
					c.document.Call("getElementById", "player_controls").Get("classList").Call("add", "hidden")
					c.setShowCardsVisible(false)
				}
			case model.Check:
				c.logAction(fmt.Sprintf("%s checks.", pu.CurrentBetter))
				c.setSeatActionBadge(pu.CurrentSeat, "Check", "act-check")
				c.playCheckTap()
			case model.Call:
				delta := newSeatBet - prevSeatBet
				if delta > 0 {
					c.logAction(fmt.Sprintf("%s calls $%d.", pu.CurrentBetter, delta))
					c.setSeatActionBadge(pu.CurrentSeat, fmt.Sprintf("Call $%d", delta), "act-call")
				} else {
					c.logAction(fmt.Sprintf("%s calls.", pu.CurrentBetter))
					c.setSeatActionBadge(pu.CurrentSeat, "Call", "act-call")
				}
			case model.Raise:
				if prevStreetBet == 0 {
					c.logAction(fmt.Sprintf("%s bets $%d.", pu.CurrentBetter, action.Bet))
					c.setSeatActionBadge(pu.CurrentSeat, fmt.Sprintf("Bet $%d", action.Bet), "act-raise")
				} else {
					c.logAction(fmt.Sprintf("%s raises to $%d.", pu.CurrentBetter, action.Bet))
					c.setSeatActionBadge(pu.CurrentSeat, fmt.Sprintf("Raise $%d", action.Bet), "act-raise")
				}
			case model.AllIn:
				c.logAction(fmt.Sprintf("%s is all-in ($%d).", pu.CurrentBetter, action.Bet))
				c.setSeatActionBadge(pu.CurrentSeat, "All-In", "act-allin")
			}

			c.renderFunds(pu.CurrentFunds)
			if pu.RoundDone {
				betSlideMs := 0
				if action.ActionType != model.Fold {
					betSlideMs = c.renderBets(pu.CurrentBets, true)
				}
				if betSlideMs > 0 || c.hasAnyBetOnFelt() {
					c.sweepingToPot = true
					c.sweepGen++
					mySweepGen := c.sweepGen
					cp := pu.Pot.Clone()
					c.pendingPot = &cp
					c.pendingPotFunds = nil
					c.pendingUncalled = nil
					gen := c.handGen
					sweepDelay := 60
					if betSlideMs > 0 {
						sweepDelay = betSlideMs + 80
					}
					var sweepFn js.Func
					sweepFn = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
						sweepFn.Release()
						if c.handGen != gen || c.sweepGen != mySweepGen {
							return nil
						}
						c.flyAllBetsToPot(gen, func() {
							if c.handGen != gen || c.sweepGen != mySweepGen {
								return
							}
							c.sweepingToPot = false
							if len(c.pendingPotFunds) > 0 {
								c.renderFunds(c.pendingPotFunds)
								c.pendingPotFunds = nil
							}
							if c.pendingPot != nil {
								c.renderPot(*c.pendingPot)
								c.pendingPot = nil
							}
						})
						return nil
					})
					js.Global().Call("setTimeout", sweepFn, sweepDelay)
				} else if !c.sweepingToPot {
					c.renderPot(pu.Pot)
				}
			} else if action.ActionType != model.Fold {
				c.renderBets(pu.CurrentBets, true)
				if !c.sweepingToPot {
					c.renderPot(pu.Pot)
				}
			} else if !c.sweepingToPot {
				c.renderPot(pu.Pot)
			}
			if len(pu.RevealedHands) > 0 {
				c.renderRevealedHands(pu.RevealedHands)
			}
			if pu.BettingDone && !pu.HandDone && c.sitting && c.player != nil && c.activeSeats[c.player.SeatIndex] && !c.revealedSeats[c.player.SeatIndex] {
				c.setShowCardsVisible(true)
			}
			c.refreshRebuyButton()
		case tableserver.DealUpdateT:
			c.sweepGen++
			if c.sweepingToPot {
				c.sweepingToPot = false
				if c.pendingUncalled != nil {
					c.applyUncalledReturnNote(c.pendingUncalled)
					c.pendingUncalled = nil
				}
				if len(c.pendingPotFunds) > 0 {
					c.renderFunds(c.pendingPotFunds)
					c.pendingPotFunds = nil
				}
				if c.pendingPot != nil {
					c.renderPot(*c.pendingPot)
					c.pendingPot = nil
				}
			}
			c.currentBet = 0
			c.clearAllBetsDOM()
			c.clearActionBadges(true)
			c.renderCommunityCards(pu.Board)
			c.playCardDeal()
			if len(pu.RevealedHands) > 0 {
				c.renderRevealedHands(pu.RevealedHands)
			}
			if pu.BettingDone && !pu.HandDone && c.sitting && c.player != nil && c.activeSeats[c.player.SeatIndex] && !c.revealedSeats[c.player.SeatIndex] {
				c.setShowCardsVisible(true)
			}
		case tableserver.HandOverUpdateT:
			c.clearActiveTurn()
			c.sweepGen++
			if c.sweepingToPot {
				c.sweepingToPot = false
				if c.pendingUncalled != nil {
					c.applyUncalledReturnNote(c.pendingUncalled)
					c.pendingUncalled = nil
				}
				if len(c.pendingPotFunds) > 0 {
					c.renderFunds(c.pendingPotFunds)
					c.pendingPotFunds = nil
				}
				if c.pendingPot != nil {
					c.renderPot(*c.pendingPot)
					c.pendingPot = nil
				}
			}
			wasActive := c.sitting && c.player != nil && c.activeSeats[c.player.SeatIndex]
			c.activeSeats = make(map[int]bool)
			c.document.Call("getElementById", "player_controls").Get("classList").Call("add", "hidden")
			isShowdown := false
			for _, winner := range pu.Winners {
				if winner.Winnings > 0 {
					seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", winner.Player.SeatIndex))
					if !seatEl.IsNull() && !seatEl.IsUndefined() {
						seatEl.Get("classList").Call("add", "winner-seat")
					}
					if len(winner.Player.Hole) > 0 {
						isShowdown = true
						c.renderSeatCards(winner.Player.SeatIndex, winner.Player.Hole)
					}
				}
			}
			if wasActive && c.player != nil && !c.revealedSeats[c.player.SeatIndex] {
				c.setShowCardsVisible(true)
			} else {
				c.setShowCardsVisible(false)
			}
			delayMs := int64(260)
			if isShowdown {
				delayMs = 450
			}
			gen := c.handGen
			startFundsRev := c.fundsRev
			winnersCopy := append([]model.Winner(nil), pu.Winners...)
			fundsCopy := append([]int(nil), pu.CurrentFunds...)
			var startAnim js.Func
			startAnim = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
				startAnim.Release()
				if c.handGen != gen {
					return nil
				}
				c.animateHandWinners(winnersCopy, fundsCopy, startFundsRev, gen)
				return nil
			})
			js.Global().Call("setTimeout", startAnim, delayMs)
		}
	case gateway.TableActionResponseT:
		if update.TableActionResponse.Err != "" {
			log.Println("TableActionResponse error", update.TableActionResponse.TableAction.TableActionType, update.TableActionResponse.Err)
			c.logAction(fmt.Sprintf("Error: %s", update.TableActionResponse.Err))
			return nil
		}
		switch update.TableActionResponse.TableAction.TableActionType {
		case tableserver.Sit:
			c.sitting = true
			c.pendingStand = false
			if c.player != nil {
				c.player.SeatIndex = update.TableActionResponse.TableAction.Seat
				seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", c.player.SeatIndex))
				seat.Call("querySelector", ".seat-nameplate").Get("classList").Call("add", "current-player")
			}
			c.standButton.Get("classList").Call("remove", "hidden")
			c.cancelStandButton.Get("classList").Call("add", "hidden")
			c.leaveTableButton.Get("classList").Call("add", "hidden")
			for i := 0; i < model.MaxTableSize; i++ {
				seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
				seat.Call("querySelector", ".sit_down_button").Get("classList").Call("add", "hidden")
			}
			c.refreshMyStackBadge()
			c.refreshRebuyButton()
		case tableserver.Stand:
			if update.TableActionResponse.TableAction.Enabled {
				c.pendingStand = true
				c.standButton.Get("classList").Call("add", "hidden")
				c.cancelStandButton.Get("classList").Call("remove", "hidden")
				if c.player != nil {
					c.setSeatStandingPending(c.player.SeatIndex, true)
				}
				c.logAction("You will stand up after this hand.")
			}
		case tableserver.Leave:
			c.table = tableserver.SerializableTable{}
			c.pendingStand = false
			c.setShowCardsVisible(false)
			c.stopBlindTimer()
			if !c.conn.IsUndefined() && !c.conn.IsNull() {
				c.conn.Call("close")
			} else {
				c.showLobby()
			}
		case tableserver.Start:
			c.table.Playing = true
			c.refreshLeaderUI()
		case tableserver.Pause:
			c.table.Paused = true
			c.refreshLeaderUI()
		case tableserver.Unpause:
			c.table.Paused = false
			c.refreshLeaderUI()
		}
	case gateway.RoundActionResponseT:
		if update.RoundActionResponse.Err != "" {
			c.logAction(fmt.Sprintf("Invalid bet: %s", update.RoundActionResponse.Err))
		} else {
			c.document.Call("getElementById", "player_controls").Get("classList").Call("add", "hidden")
		}
	}

	return nil
}

func (c *Client) spawnWinFloatBadge(seatIndex, winnings int) {
	if winnings <= 0 {
		return
	}
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seatIndex))
	if seatEl.IsNull() || seatEl.IsUndefined() {
		return
	}
	badge := c.document.Call("createElement", "div")
	badge.Set("className", "win-float-badge")
	badge.Set("textContent", fmt.Sprintf("+$%d", winnings))
	seatEl.Call("appendChild", badge)

	var removeFn js.Func
	removeFn = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		badge.Call("remove")
		removeFn.Release()
		return nil
	})
	js.Global().Call("setTimeout", removeFn, 1600)
}

func (c *Client) updateSingleSeatFundsDisplay(seatIndex, funds int) {
	if seatIndex < 0 || seatIndex >= model.MaxTableSize {
		return
	}
	c.currentFunds[seatIndex] = funds
	if c.table.Table.Players[seatIndex] != nil {
		c.table.Table.Players[seatIndex].Funds = funds
	}
	if c.player != nil && c.sitting && c.player.SeatIndex == seatIndex {
		c.myFunds = funds
	}
	seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seatIndex))
	if !seat.IsNull() && !seat.IsUndefined() {
		fundsDiv := seat.Call("querySelector", ".player_funds")
		if funds > 0 {
			fundsDiv.Set("textContent", fmt.Sprintf("$%d", funds))
		} else {
			fundsDiv.Set("textContent", "")
		}
	}
	c.refreshMyStackBadge()
}

func (c *Client) animateHandWinners(winners []model.Winner, currentFunds []int, startFundsRev [model.MaxTableSize]int, gen int) {
	syncUnchangedFunds := func() {
		for i, f := range currentFunds {
			if i >= model.MaxTableSize {
				break
			}
			if c.fundsRev[i] == startFundsRev[i] {
				c.updateSingleSeatFundsDisplay(i, f)
			}
		}
	}

	payouts := model.OrderPayouts(winners)
	if len(payouts) == 0 {
		syncUnchangedFunds()
		c.refreshRebuyButton()
		return
	}

	// Log each winner's total cleanly in the activity log.
	winnerTotals := make(map[string]int)
	winnerOrder := make([]string, 0, len(payouts))
	playerMap := make(map[string]model.Player)
	potWinnerCount := make(map[int]int)
	for _, w := range payouts {
		potWinnerCount[w.PotIndex]++
		if _, seen := winnerTotals[w.Player.Name]; !seen {
			winnerOrder = append(winnerOrder, w.Player.Name)
		}
		winnerTotals[w.Player.Name] += w.Winnings
		playerMap[w.Player.Name] = w.Player
	}
	for _, name := range winnerOrder {
		wp := playerMap[name]
		if wp.Hole != nil {
			c.logAction(fmt.Sprintf("%s wins $%d with %s.", name, winnerTotals[name], poker.RankString(wp.HandRank)))
		} else {
			c.logAction(fmt.Sprintf("%s wins $%d.", name, winnerTotals[name]))
		}
	}

	potDiv := c.document.Call("getElementById", "pot")
	potSeenSoFar := make(map[int]int)
	potRemaining := make(map[int]int)
	for _, w := range payouts {
		potRemaining[w.PotIndex] += w.Winnings
	}

	// Process payouts strictly one at a time, starting with the biggest pot winner.
	var runPayout func(idx int)
	runPayout = func(idx int) {
		if c.handGen != gen {
			return
		}
		if idx >= len(payouts) {
			potDiv.Set("textContent", "")
			c.potTotal = 0
			c.renderedPotAmounts = nil
			c.renderedPotTableTotal = 0
			syncUnchangedFunds()
			c.refreshRebuyButton()
			return
		}

		w := payouts[idx]
		potSeenSoFar[w.PotIndex]++
		isLastForPot := potSeenSoFar[w.PotIndex] >= potWinnerCount[w.PotIndex]
		remAfter := potRemaining[w.PotIndex] - w.Winnings
		if remAfter < 0 {
			remAfter = 0
		}
		potRemaining[w.PotIndex] = remAfter

		subPotEl := potDiv.Call("querySelector", fmt.Sprintf("[data-pot-index='%d']", w.PotIndex))
		foundSubPot := !subPotEl.IsNull() && !subPotEl.IsUndefined()

		onPayoutArrived := func() {
			if c.handGen != gen {
				return
			}
			c.potTotal -= w.Winnings
			if c.potTotal < 0 {
				c.potTotal = 0
			}
			if c.fundsRev[w.Player.SeatIndex] == startFundsRev[w.Player.SeatIndex] {
				c.updateSingleSeatFundsDisplay(w.Player.SeatIndex, c.currentFunds[w.Player.SeatIndex]+w.Winnings)
			}
			c.spawnWinFloatBadge(w.Player.SeatIndex, w.Winnings)
			if c.player != nil && w.Player.Name == c.player.Name {
				c.playWinChime()
			}
			if idx+1 < len(payouts) {
				var nextFn js.Func
				nextFn = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
					nextFn.Release()
					runPayout(idx + 1)
					return nil
				})
				js.Global().Call("setTimeout", nextFn, 240)
			} else {
				runPayout(idx + 1)
			}
		}

		c.flyPayoutToSeat(w.Winnings, remAfter, subPotEl, foundSubPot, potDiv, w.Player.SeatIndex, isLastForPot, gen, onPayoutArrived)
	}

	// If any uncollected bets remain on the felt (e.g. fold win), sweep them cleanly into the pot
	// FIRST and wait for that short sweep to finish before starting sequential payouts.
	hasUncollectedBets := false
	for i := 0; i < model.MaxTableSize; i++ {
		betEl := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", i))
		if !betEl.IsNull() && !betEl.IsUndefined() && betEl.Get("childElementCount").Int() > 0 {
			hasUncollectedBets = true
			break
		}
	}
	if hasUncollectedBets {
		c.flyAllBetsToPot(gen, func() {
			if c.handGen != gen {
				return
			}
			runPayout(0)
		})
		return
	}

	runPayout(0)
}

func (c *Client) refreshTableInfo() {
	infoEl := c.document.Call("getElementById", "table_info_text")
	if infoEl.IsNull() || infoEl.IsUndefined() {
		return
	}
	bb := c.table.TableConfig.ModelConfig.MinBet
	if bb <= 0 {
		bb = c.bigBlind
	}
	if bb <= 0 {
		bb = 20
	}
	infoEl.Set("textContent", fmt.Sprintf("%s · $%d/$%d", c.table.Name, bb/2, bb))
	c.refreshMyStackBadge()
	pausedBadge := c.document.Call("getElementById", "table_paused_badge")
	if !pausedBadge.IsNull() && !pausedBadge.IsUndefined() {
		if c.table.Paused {
			pausedBadge.Get("classList").Call("remove", "hidden")
		} else {
			pausedBadge.Get("classList").Call("add", "hidden")
		}
	}
}

func (c *Client) refreshMyStackBadge() {
	stackEl := c.document.Call("getElementById", "my_stack_badge")
	if stackEl.IsNull() || stackEl.IsUndefined() {
		return
	}
	// When seated, the player's stack is already displayed directly beneath their seat.
	if c.player == nil || c.table.Name == "" || c.sitting {
		stackEl.Get("classList").Call("add", "hidden")
		return
	}
	stackEl.Set("textContent", fmt.Sprintf("Stack: $%d", c.myFunds))
	stackEl.Get("classList").Call("remove", "hidden")
}

func (c *Client) refreshLeaderUI() {
	isLeader := c.player != nil && c.table.AdminName != "" && c.player.Name == c.table.AdminName
	canEditChips := isLeader && (!c.table.Playing || c.table.Paused)

	c.startGameButton.Get("classList").Call("add", "hidden")
	c.pauseGameButton.Get("classList").Call("add", "hidden")
	c.unpauseGameButton.Get("classList").Call("add", "hidden")
	c.hostControlsButton.Get("classList").Call("add", "hidden")

	if isLeader {
		c.hostControlsButton.Get("classList").Call("remove", "hidden")
		if c.table.Paused {
			c.unpauseGameButton.Get("classList").Call("remove", "hidden")
		} else if c.table.Playing {
			c.pauseGameButton.Get("classList").Call("remove", "hidden")
		} else {
			c.startGameButton.Get("classList").Call("remove", "hidden")
		}
	} else {
		c.hideHostControls()
	}

	for i, p := range c.table.Table.Players {
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		if seat.IsNull() || seat.IsUndefined() {
			continue
		}
		star := seat.Call("querySelector", ".leader-star")
		playerNameEl := seat.Call("querySelector", ".player_name")
		if p != nil {
			if p.Name == c.table.AdminName {
				star.Get("classList").Call("remove", "hidden")
			} else {
				star.Get("classList").Call("add", "hidden")
			}
			if canEditChips {
				pName := p.Name
				playerNameEl.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
					c.showChipCountModal(pName)
					return nil
				}))
				playerNameEl.Get("style").Set("cursor", "pointer")
			} else {
				playerNameEl.Set("onclick", js.Undefined())
				playerNameEl.Get("style").Set("cursor", "default")
			}
		} else {
			star.Get("classList").Call("add", "hidden")
			playerNameEl.Set("onclick", js.Undefined())
			playerNameEl.Get("style").Set("cursor", "default")
		}
	}

	if !c.hostControlsModal.Get("classList").Call("contains", "hidden").Bool() {
		c.syncHostControlsModalState()
	}
	c.refreshTableInfo()
}

func (c *Client) refreshRebuyButton() {
	if c.player == nil || c.defaultFunds <= 0 || !c.table.TableConfig.ModelConfig.AllowRebuy {
		c.rebuyButton.Get("classList").Call("add", "hidden")
		return
	}
	inActiveHand := c.sitting && c.table.Playing && c.activeSeats[c.player.SeatIndex]
	funds := c.myFunds
	if c.sitting && c.player.SeatIndex >= 0 && c.player.SeatIndex < model.MaxTableSize {
		funds = c.currentFunds[c.player.SeatIndex]
	}
	if !inActiveHand && funds < c.defaultFunds {
		c.rebuyButton.Set("textContent", fmt.Sprintf("Rebuy to $%d", c.defaultFunds))
		c.rebuyButton.Get("classList").Call("remove", "hidden")
	} else {
		c.rebuyButton.Get("classList").Call("add", "hidden")
	}
}

func (c *Client) configureBetControls() {
	if c.player == nil || !c.sitting || c.player.SeatIndex < 0 || c.player.SeatIndex >= model.MaxTableSize {
		return
	}
	mySeat := c.player.SeatIndex
	myBet := c.currentBets[mySeat]
	myFunds := c.currentFunds[mySeat]
	c.maxBet = myBet + myFunds
	toCall := c.currentBet - myBet
	if toCall < 0 {
		toCall = 0
	}

	if toCall == 0 {
		c.checkCallAction = model.Check
		c.checkCallButton.Set("textContent", "Check")
	} else if toCall >= myFunds {
		c.checkCallAction = model.AllIn
		c.checkCallButton.Set("textContent", fmt.Sprintf("Call All-In ($%d)", myFunds))
	} else {
		c.checkCallAction = model.Call
		c.checkCallButton.Set("textContent", fmt.Sprintf("Call $%d", toCall))
	}

	// Check if any other active player in the hand still has chips to contest a raise.
	hasOtherBetter := false
	if len(c.activeSeats) > 1 {
		for seatIdx, active := range c.activeSeats {
			if active && seatIdx != mySeat && c.currentFunds[seatIdx] > 0 {
				hasOtherBetter = true
				break
			}
		}
	} else {
		for i, p := range c.table.Table.Players {
			if p != nil && i != mySeat && c.currentFunds[i] > 0 {
				hasOtherBetter = true
				break
			}
		}
	}

	sizingRow := c.document.Call("getElementById", "bet_sizing_row")
	if myFunds <= toCall || !hasOtherBetter {
		c.betButton.Get("classList").Call("add", "hidden")
		c.allInButton.Get("classList").Call("add", "hidden")
		sizingRow.Get("classList").Call("add", "hidden")
		return
	}

	c.betButton.Get("classList").Call("remove", "hidden")
	c.allInButton.Get("classList").Call("remove", "hidden")
	sizingRow.Get("classList").Call("remove", "hidden")
	c.allInButton.Set("textContent", fmt.Sprintf("All-In ($%d)", c.maxBet))

	bb := c.bigBlind
	if bb <= 0 {
		bb = 20
	}
	if c.currentBet == 0 {
		c.minRaiseTo = bb
	} else {
		c.minRaiseTo = c.currentBet + bb
	}
	if c.minRaiseTo > c.maxBet {
		c.minRaiseTo = c.maxBet
	}

	c.betSlider.Set("min", c.minRaiseTo)
	c.betSlider.Set("max", c.maxBet)
	c.betSlider.Set("step", 1)
	c.betInput.Set("min", c.minRaiseTo)
	c.betInput.Set("max", c.maxBet)
	c.setBetSizingValue(c.minRaiseTo)
}

func (c *Client) setBetSizingValue(val int) {
	clamped := clampInt(val, c.minRaiseTo, c.maxBet)
	c.betSlider.Set("value", clamped)
	c.betInput.Set("value", clamped)
	c.syncBetButtonLabel(clamped)
}

func (c *Client) syncBetButtonLabel(val int) {
	if c.currentBet == 0 {
		c.betButton.Set("textContent", fmt.Sprintf("Bet $%d", val))
	} else {
		c.betButton.Set("textContent", fmt.Sprintf("Raise to $%d", val))
	}
}

func (c *Client) computePotPreset(fraction float64) int {
	bb := c.bigBlind
	if bb <= 0 {
		bb = 20
	}
	totalOnTable := c.potTotal
	for _, b := range c.currentBets {
		totalOnTable += b
	}
	toCall := 0
	if c.player != nil && c.sitting {
		toCall = c.currentBet - c.currentBets[c.player.SeatIndex]
		if toCall < 0 {
			toCall = 0
		}
	}
	raiseDelta := int(float64(totalOnTable+toCall) * fraction)
	if raiseDelta < bb {
		raiseDelta = bb
	}
	return clampInt(c.currentBet+raiseDelta, c.minRaiseTo, c.maxBet)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (c *Client) renderDealer(dealerName string) {
	for i := 0; i < model.MaxTableSize; i++ {
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		dealerChip := seat.Call("querySelector", ".dealer-chip")
		dealerChip.Get("classList").Call("add", "hidden")
		playerName := seat.Call("querySelector", ".player_name").Get("textContent").String()
		if playerName != "" && playerName == dealerName {
			dealerChip.Get("classList").Call("remove", "hidden")
		}
	}
}

func (c *Client) removeDealerChip() {
	for i := 0; i < model.MaxTableSize; i++ {
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		seat.Call("querySelector", ".dealer-chip").Get("classList").Call("add", "hidden")
	}
}

func (c *Client) hasAnyBetOnFelt() bool {
	for i := 0; i < model.MaxTableSize; i++ {
		if c.currentBets[i] > 0 {
			return true
		}
		betEl := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", i))
		if !betEl.IsNull() && !betEl.IsUndefined() && betEl.Get("childElementCount").Int() > 0 {
			return true
		}
	}
	return false
}

func (c *Client) clearAllBetsDOM() {
	for i := 0; i < model.MaxTableSize; i++ {
		c.betAnimGen[i]++
		c.currentBets[i] = 0
		betDiv := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", i))
		if !betDiv.IsNull() && !betDiv.IsUndefined() {
			betDiv.Set("textContent", "")
			betDiv.Call("removeAttribute", "data-bet-amount")
			betDiv.Get("style").Set("opacity", "1")
		}
	}
}

func (c *Client) hideAllBetTimers() {
	c.clearBetTimerLoop()
	for i := 0; i < model.MaxTableSize; i++ {
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		if seat.IsNull() || seat.IsUndefined() {
			continue
		}
		tb := seat.Call("querySelector", ".timer-bar")
		if !tb.IsNull() && !tb.IsUndefined() {
			tb.Get("classList").Call("add", "hidden")
		}
	}
}

func (c *Client) renderBets(currentBets []int, animateIncrease bool) int {
	maxSlideMs := 0
	gen := c.handGen
	prevBets := c.currentBets
	// Pass 1: update all currentBets up front so tableTotalChips() sees the full table
	// total before any individual seat's chip cluster is planned.
	for i := 0; i < model.MaxTableSize; i++ {
		if i < len(currentBets) {
			c.currentBets[i] = currentBets[i]
		} else {
			c.currentBets[i] = 0
		}
	}
	// Pass 2: render or animate each seat's bet.
	for i := 0; i < model.MaxTableSize; i++ {
		bet := c.currentBets[i]
		prev := prevBets[i]
		betDiv := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", i))
		if bet <= 0 {
			c.betAnimGen[i]++
			betDiv.Set("textContent", "")
			betDiv.Call("removeAttribute", "data-bet-amount")
			betDiv.Get("style").Set("opacity", "1")
			continue
		}
		if animateIncrease && bet > prev {
			c.betAnimGen[i]++
			animGen := c.betAnimGen[i]
			if prev > 0 {
				// Keep the existing chips visibly sitting on the felt and slide only the added delta.
				curAttr := betDiv.Call("getAttribute", "data-bet-amount")
				if curAttr.IsNull() || curAttr.IsUndefined() || curAttr.String() != strconv.Itoa(prev) || betDiv.Get("childElementCount").Int() == 0 {
					betDiv.Set("textContent", "")
					c.renderChipStack(betDiv, prev)
					betDiv.Call("setAttribute", "data-bet-amount", strconv.Itoa(prev))
				}
				betDiv.Get("style").Set("opacity", "1")
				if c.slideAdditionalChipsToDiv(i, betDiv, bet-prev, bet, gen, animGen) {
					maxSlideMs = 240
					continue
				}
			} else {
				betDiv.Set("textContent", "")
				c.renderChipStack(betDiv, bet)
				betDiv.Call("setAttribute", "data-bet-amount", strconv.Itoa(bet))
				if c.slideBetFromSeatToDiv(i, betDiv, gen, animGen) {
					maxSlideMs = 240
					continue
				}
			}
		}
		c.betAnimGen[i]++
		betDiv.Set("textContent", "")
		c.renderChipStack(betDiv, bet)
		betDiv.Call("setAttribute", "data-bet-amount", strconv.Itoa(bet))
		betDiv.Get("style").Set("opacity", "1")
	}
	return maxSlideMs
}

func (c *Client) tableTotalChips() int {
	total := c.potTotal
	for i := 0; i < model.MaxTableSize; i++ {
		total += c.currentFunds[i] + c.currentBets[i]
	}
	if total <= 0 {
		if c.defaultFunds > 0 {
			total = c.defaultFunds * 2
		} else if c.bigBlind > 0 {
			total = c.bigBlind * 40
		} else {
			total = 400
		}
	}
	return total
}

func (c *Client) buildChipStackCol(colors []string) js.Value {
	colEl := c.document.Call("createElement", "div")
	colEl.Set("className", "chip-stack-col")
	colHeight := 28
	if len(colors) > 1 {
		colHeight = 28 + (len(colors)-1)*3
	}
	colEl.Get("style").Set("height", fmt.Sprintf("%dpx", colHeight))
	for row, color := range colors {
		chip := c.document.Call("createElement", "img")
		chip.Set("src", fmt.Sprintf("assets/poker chips/%s.png", color))
		chip.Set("className", "chip-sprite")
		chip.Get("style").Set("bottom", fmt.Sprintf("%dpx", row*3))
		chip.Get("style").Set("left", "0px")
		chip.Get("style").Set("zIndex", strconv.Itoa(1+row))
		colEl.Call("appendChild", chip)
	}
	return colEl
}

func (c *Client) buildChipCanvas(amount int) js.Value {
	canvas := c.document.Call("createElement", "div")
	canvas.Set("className", "chip-stack-canvas")

	cluster := model.PlanChipCluster(amount, c.tableTotalChips())
	for _, st := range cluster.Stacks {
		colEl := c.buildChipStackCol(st.Colors)
		colEl.Get("style").Set("left", fmt.Sprintf("%dpx", st.X))
		colEl.Get("style").Set("bottom", fmt.Sprintf("%dpx", st.Y))
		colEl.Get("style").Set("zIndex", strconv.Itoa(st.Z))
		canvas.Call("appendChild", colEl)
	}

	w := cluster.Width
	h := cluster.Height
	if w < 28 {
		w = 28
	}
	if h < 28 {
		h = 28
	}
	canvas.Get("style").Set("width", fmt.Sprintf("%dpx", w))
	canvas.Get("style").Set("height", fmt.Sprintf("%dpx", h))
	return canvas
}

func (c *Client) renderChipStack(container js.Value, amount int) {
	if amount <= 0 {
		return
	}
	wrap := c.document.Call("createElement", "div")
	wrap.Set("className", "chip-stack-wrap")
	wrap.Call("appendChild", c.buildChipCanvas(amount))

	pill := c.document.Call("createElement", "div")
	pill.Set("className", "chip-amount-pill")
	pill.Set("textContent", fmt.Sprintf("$%d", amount))
	wrap.Call("appendChild", pill)

	container.Call("appendChild", wrap)
}

type stackSnap struct {
	srcEl   js.Value
	cloneEl js.Value
	left    float64
	top     float64
	w       float64
	h       float64
	relX    float64
	relY    float64
	zIndex  int
}

func (c *Client) launchFlyingNodeTo(node js.Value, fromLeft, fromTop, fw, fh, toLeft, toTop float64, zIndex, durationMs int, autoRemove bool, onDone func()) js.Value {
	scale := c.tableScale
	if scale <= 0 {
		scale = 1.0
	}
	node.Call("removeAttribute", "id")
	node.Set("className", "flying-chips")
	style := node.Get("style")
	style.Set("position", "fixed")
	style.Set("left", fmt.Sprintf("%.1fpx", fromLeft))
	style.Set("top", fmt.Sprintf("%.1fpx", fromTop))
	style.Set("width", fmt.Sprintf("%.1fpx", fw/scale))
	style.Set("height", fmt.Sprintf("%.1fpx", fh/scale))
	style.Set("transformOrigin", "top left")
	style.Set("zIndex", strconv.Itoa(500+zIndex))
	style.Set("transition", fmt.Sprintf("transform %dms cubic-bezier(0.22, 0.04, 0.22, 1)", durationMs))
	style.Set("transform", fmt.Sprintf("translate3d(0px, 0px, 0px) scale(%.4f)", scale))
	style.Set("opacity", "1")
	c.document.Get("body").Call("appendChild", node)

	dx := toLeft - fromLeft
	dy := toTop - fromTop

	finished := false
	var onEnd js.Func
	cleanup := func() {
		if finished {
			return
		}
		finished = true
		node.Call("removeEventListener", "transitionend", onEnd)
		onEnd.Release()
		if autoRemove {
			node.Call("remove")
		}
		if onDone != nil {
			onDone()
		}
	}

	onEnd = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		cleanup()
		return nil
	})
	node.Call("addEventListener", "transitionend", onEnd)

	var raf1, raf2 js.Func
	raf1 = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		raf2 = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			style.Set("transform", fmt.Sprintf("translate3d(%.1fpx, %.1fpx, 0px) scale(%.4f)", dx, dy, scale))
			raf2.Release()
			return nil
		})
		js.Global().Call("requestAnimationFrame", raf2)
		raf1.Release()
		return nil
	})
	js.Global().Call("requestAnimationFrame", raf1)

	var fallback js.Func
	fallback = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		cleanup()
		fallback.Release()
		return nil
	})
	js.Global().Call("setTimeout", fallback, durationMs+80)
	return node
}

func (c *Client) snapshotClusterStacks(container js.Value) ([]stackSnap, float64, float64) {
	cols := container.Call("querySelectorAll", ".chip-stack-col")
	n := cols.Length()
	if n == 0 {
		return nil, 0, 0
	}
	snaps := make([]stackSnap, 0, n)
	minL, minT := 1e9, 1e9
	maxR, maxB := -1e9, -1e9
	for i := 0; i < n; i++ {
		col := cols.Index(i)
		r := col.Call("getBoundingClientRect")
		fw := r.Get("width").Float()
		fh := r.Get("height").Float()
		if fw <= 0 || fh <= 0 {
			continue
		}
		l := r.Get("left").Float()
		t := r.Get("top").Float()
		if l < minL {
			minL = l
		}
		if t < minT {
			minT = t
		}
		if l+fw > maxR {
			maxR = l + fw
		}
		if t+fh > maxB {
			maxB = t + fh
		}
		z, _ := strconv.Atoi(col.Get("style").Get("zIndex").String())
		snaps = append(snaps, stackSnap{
			srcEl:  col,
			left:   l,
			top:    t,
			w:      fw,
			h:      fh,
			zIndex: z,
		})
	}
	if len(snaps) == 0 {
		return nil, 0, 0
	}
	cx := (minL + maxR) / 2
	cy := (minT + maxB) / 2
	for i := range snaps {
		snaps[i].relX = (snaps[i].left + snaps[i].w/2) - cx
		snaps[i].relY = (snaps[i].top + snaps[i].h/2) - cy
	}
	return snaps, cx, cy
}

// seatChipPoint returns an interpolated point between seat i's center (fracToBet=0)
// and its felt bet spot #player_bet_i (fracToBet=1). Using fracToBet=0.42 starts bets
// cleanly from the rail edge in front of the player; fracToBet=1.0 lands won chips on
// the green felt directly in front of the player without covering their name or cards.
func (c *Client) seatChipPoint(seatIdx int, fracToBet float64) (float64, float64, bool) {
	seatEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seatIdx))
	if seatEl.IsNull() || seatEl.IsUndefined() {
		return 0, 0, false
	}
	seatRect := seatEl.Call("getBoundingClientRect")
	if seatRect.Get("width").Float() <= 0 || seatRect.Get("height").Float() <= 0 {
		return 0, 0, false
	}
	seatCX := seatRect.Get("left").Float() + seatRect.Get("width").Float()/2
	seatCY := seatRect.Get("top").Float() + seatRect.Get("height").Float()/2

	betEl := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", seatIdx))
	if betEl.IsNull() || betEl.IsUndefined() {
		return seatCX, seatCY, true
	}
	betRect := betEl.Call("getBoundingClientRect")
	betCX := betRect.Get("left").Float() + betRect.Get("width").Float()/2
	betCY := betRect.Get("top").Float() + betRect.Get("height").Float()/2
	if betCX == 0 && betCY == 0 {
		return seatCX, seatCY, true
	}
	return seatCX + (betCX-seatCX)*fracToBet, seatCY + (betCY-seatCY)*fracToBet, true
}

// buildSynthClusterSnaps builds detached stack elements for amount centered at (cx, cy)
// in viewport-scaled coordinates matching tableScale.
func (c *Client) buildSynthClusterSnaps(amount int, cx, cy float64) []stackSnap {
	cluster := model.PlanChipCluster(amount, c.tableTotalChips())
	if len(cluster.Stacks) == 0 {
		return nil
	}
	scale := c.tableScale
	if scale <= 0 {
		scale = 1.0
	}
	originLeft := cx - float64(cluster.Width)*scale/2
	originBottom := cy + float64(cluster.Height)*scale/2
	colW := 28.0 * scale
	snaps := make([]stackSnap, 0, len(cluster.Stacks))
	for _, st := range cluster.Stacks {
		colEl := c.buildChipStackCol(st.Colors)
		colH := float64(28+(len(st.Colors)-1)*3) * scale
		l := originLeft + float64(st.X)*scale
		t := originBottom - float64(st.Y)*scale - colH
		snaps = append(snaps, stackSnap{
			cloneEl: colEl,
			left:    l,
			top:     t,
			w:       colW,
			h:       colH,
			relX:    (l + colW/2) - cx,
			relY:    (t + colH/2) - cy,
			zIndex:  st.Z,
		})
	}
	return snaps
}

// slideBetFromSeatToDiv slides a fresh street bet (prev == 0) in one crisp direct move
// from the player's rail edge to its exact rendered positions inside betDiv.
func (c *Client) slideBetFromSeatToDiv(seatIdx int, betDiv js.Value, gen, animGen int) bool {
	if betDiv.IsNull() || betDiv.IsUndefined() {
		return false
	}
	fromCX, fromCY, ok := c.seatChipPoint(seatIdx, 0.42)
	if !ok {
		return false
	}
	snaps, _, _ := c.snapshotClusterStacks(betDiv)
	if len(snaps) == 0 {
		return false
	}

	betDiv.Get("style").Set("opacity", "0")
	c.playChipSlide(len(snaps))

	const slideDur = 240
	for i, s := range snaps {
		clone := s.srcEl.Call("cloneNode", true)
		fromLeft := fromCX + s.relX - s.w/2
		fromTop := fromCY + s.relY - s.h/2
		var cb func()
		if i == len(snaps)-1 {
			cb = func() {
				if c.handGen == gen && c.betAnimGen[seatIdx] == animGen {
					betDiv.Get("style").Set("opacity", "1")
				}
			}
		}
		c.launchFlyingNodeTo(clone, fromLeft, fromTop, s.w, s.h, s.left, s.top, s.zIndex, slideDur, true, cb)
	}
	return true
}

// slideAdditionalChipsToDiv keeps the existing bet stack visibly sitting in betDiv
// and slides only the added delta chips from the player's rail edge directly into
// betDiv, merging betDiv to finalBet upon arrival.
func (c *Client) slideAdditionalChipsToDiv(seatIdx int, betDiv js.Value, delta, finalBet, gen, animGen int) bool {
	if delta <= 0 || betDiv.IsNull() || betDiv.IsUndefined() {
		return false
	}
	fromCX, fromCY, ok := c.seatChipPoint(seatIdx, 0.42)
	if !ok {
		return false
	}
	targetEl := betDiv.Call("querySelector", ".chip-stack-canvas")
	if targetEl.IsNull() || targetEl.IsUndefined() {
		targetEl = betDiv
	}
	targetRect := targetEl.Call("getBoundingClientRect")
	if targetRect.Get("width").Float() <= 0 || targetRect.Get("height").Float() <= 0 {
		return false
	}
	toCX := targetRect.Get("left").Float() + targetRect.Get("width").Float()/2
	toCY := targetRect.Get("top").Float() + targetRect.Get("height").Float()/2

	snaps := c.buildSynthClusterSnaps(delta, fromCX, fromCY)
	if len(snaps) == 0 {
		return false
	}

	c.playChipSlide(len(snaps))

	const slideDur = 240
	for i, s := range snaps {
		toLeft := toCX + s.relX - s.w/2
		toTop := toCY + s.relY - s.h/2
		var cb func()
		if i == len(snaps)-1 {
			cb = func() {
				if c.handGen == gen && c.betAnimGen[seatIdx] == animGen {
					betDiv.Set("textContent", "")
					c.renderChipStack(betDiv, finalBet)
					betDiv.Call("setAttribute", "data-bet-amount", strconv.Itoa(finalBet))
					betDiv.Get("style").Set("opacity", "1")
				}
			}
		}
		c.launchFlyingNodeTo(s.cloneEl, s.left, s.top, s.w, s.h, toLeft, toTop, 20+s.zIndex, slideDur, true, cb)
	}
	return true
}

// flyClusterDirectly slides all physical stacks in fromEl together in one crisp direct
// move to toEl (preserving each stack's relative cluster geometry). Used for mid-hand sweeps.
func (c *Client) flyClusterDirectly(fromEl, toEl js.Value, durationMs int, playSound bool, onDone func()) bool {
	if fromEl.IsNull() || fromEl.IsUndefined() || toEl.IsNull() || toEl.IsUndefined() {
		if onDone != nil {
			onDone()
		}
		return false
	}
	toRect := toEl.Call("getBoundingClientRect")
	if toRect.Get("width").Float() <= 0 || toRect.Get("height").Float() <= 0 {
		if onDone != nil {
			onDone()
		}
		return false
	}
	snaps, _, _ := c.snapshotClusterStacks(fromEl)
	if len(snaps) == 0 {
		if onDone != nil {
			onDone()
		}
		return false
	}

	toCX := toRect.Get("left").Float() + toRect.Get("width").Float()/2
	toCY := toRect.Get("top").Float() + toRect.Get("height").Float()/2
	if playSound {
		c.playChipSlide(len(snaps))
	}
	for i, s := range snaps {
		clone := s.srcEl.Call("cloneNode", true)
		toLeft := toCX + s.relX - s.w/2
		toTop := toCY + s.relY - s.h/2
		var cb func()
		if i == len(snaps)-1 {
			cb = onDone
		}
		c.launchFlyingNodeTo(clone, s.left, s.top, s.w, s.h, toLeft, toTop, s.zIndex, durationMs, true, cb)
	}
	return true
}

// flyPayoutToSeat animates a single end-of-hand payout from its specific sub-pot element
// to the felt directly in front of the winning seat (never overlapping nameplate/cards),
// leaving all other sub-pots in #pot completely untouched and visible.
// For big payouts (5-7 stacks), it slides full stacks in two cohesive trips (e.g. 3 stacks first,
// pause while the remaining 3 wait in the sub-pot, then the other 3 slide directly into place).
func (c *Client) flyPayoutToSeat(winnings, remAfter int, subPotEl js.Value, foundSubPot bool, potDiv js.Value, seatIdx int, isLastForPot bool, gen int, onDone func()) {
	toCX, toCY, ok := c.seatChipPoint(seatIdx, 1.0)
	if !ok {
		if onDone != nil {
			onDone()
		}
		return
	}

	anchorEl := potDiv
	if foundSubPot {
		anchorEl = subPotEl
	}
	if anchorEl.IsNull() || anchorEl.IsUndefined() {
		if onDone != nil {
			onDone()
		}
		return
	}
	anchorRect := anchorEl.Call("getBoundingClientRect")
	if anchorRect.Get("width").Float() <= 0 || anchorRect.Get("height").Float() <= 0 {
		if onDone != nil {
			onDone()
		}
		return
	}

	var snaps []stackSnap
	hideSourceStacks := false
	if foundSubPot && isLastForPot {
		snaps, _, _ = c.snapshotClusterStacks(subPotEl)
		if len(snaps) > 0 {
			hideSourceStacks = true
		}
	}
	if len(snaps) == 0 {
		// Split-pot partial share (more winners remain for this sub-pot) or fallback:
		// synthesize the winner's share centered on this sub-pot without touching any other sub-pot.
		canvasEl := anchorEl.Call("querySelector", ".chip-stack-canvas")
		posRect := anchorRect
		if !canvasEl.IsNull() && !canvasEl.IsUndefined() {
			cr := canvasEl.Call("getBoundingClientRect")
			if cr.Get("width").Float() > 0 && cr.Get("height").Float() > 0 {
				posRect = cr
			}
		}
		potCX := posRect.Get("left").Float() + posRect.Get("width").Float()/2
		potCY := posRect.Get("top").Float() + posRect.Get("height").Float()/2
		snaps = c.buildSynthClusterSnaps(winnings, potCX, potCY)
		if len(snaps) == 0 {
			if onDone != nil {
				onDone()
			}
			return
		}
	}

	makeNode := func(s stackSnap) js.Value {
		if !s.cloneEl.IsUndefined() && !s.cloneEl.IsNull() {
			return s.cloneEl
		}
		return s.srcEl.Call("cloneNode", true)
	}

	updateSplitSubPot := func(rem int) {
		if !foundSubPot || isLastForPot {
			return
		}
		if rem > 0 {
			subPotEl.Set("textContent", "")
			c.renderChipStack(subPotEl, rem)
			subPotEl.Call("setAttribute", "data-pot-amount", strconv.Itoa(rem))
		} else {
			subPotEl.Get("style").Set("opacity", "0")
		}
	}

	// Hide only this specific sub-pot's pill/container (keeping its flexbox box in place
	// so sibling sub-pots do not jump sideways before their turn to slide).
	hideSubPot := func() {
		if !foundSubPot || !isLastForPot {
			return
		}
		pills := subPotEl.Call("querySelectorAll", ".chip-amount-pill")
		for p := 0; p < pills.Length(); p++ {
			pills.Index(p).Get("style").Set("opacity", "0")
		}
		if !hideSourceStacks {
			subPotEl.Get("style").Set("opacity", "0")
		}
	}

	// Big payout (5-7 stacks): slide full stacks in two cohesive trips (e.g. 3 then 3)
	// with a visible pause in between while Trip 1 rests in front of the winner and Trip 2 waits in the sub-pot.
	if len(snaps) >= 5 {
		wave1Count := (len(snaps) + 1) / 2 // 6 -> 3+3, 5 -> 3+2, 7 -> 4+3
		split := len(snaps) - wave1Count
		wave1 := snaps[split:] // front half slides first
		wave2 := snaps[:split] // back half waits in sub-pot, then slides to complete destination structure

		const wave1Dur = 480
		const pauseMs = 340
		const wave2Dur = 500
		const settleMs = 220

		var landedNodes []js.Value
		c.playChipSlide(len(wave1))
		if foundSubPot && !isLastForPot {
			updateSplitSubPot(remAfter + winnings/2)
		}
		for _, s := range wave1 {
			if hideSourceStacks {
				s.srcEl.Get("style").Set("opacity", "0")
			}
			toLeft := toCX + s.relX - s.w/2
			toTop := toCY + s.relY - s.h/2
			node := c.launchFlyingNodeTo(makeNode(s), s.left, s.top, s.w, s.h, toLeft, toTop, s.zIndex, wave1Dur, false, nil)
			landedNodes = append(landedNodes, node)
		}

		var w2Fn js.Func
		w2Fn = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			w2Fn.Release()
			if c.handGen != gen {
				for _, n := range landedNodes {
					n.Call("remove")
				}
				return nil
			}
			c.playChipSlide(len(wave2))
			if foundSubPot && !isLastForPot {
				updateSplitSubPot(remAfter)
			}
			hideSubPot()
			for idx, s := range wave2 {
				if hideSourceStacks {
					s.srcEl.Get("style").Set("opacity", "0")
				}
				toLeft := toCX + s.relX - s.w/2
				toTop := toCY + s.relY - s.h/2
				var cb func()
				if idx == len(wave2)-1 {
					cb = func() {
						var cleanFn js.Func
						cleanFn = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
							cleanFn.Release()
							for _, n := range landedNodes {
								n.Call("remove")
							}
							if foundSubPot && isLastForPot {
								subPotEl.Get("style").Set("opacity", "0")
							}
							if onDone != nil {
								onDone()
							}
							return nil
						})
						js.Global().Call("setTimeout", cleanFn, settleMs)
					}
				}
				node := c.launchFlyingNodeTo(makeNode(s), s.left, s.top, s.w, s.h, toLeft, toTop, s.zIndex, wave2Dur, false, cb)
				landedNodes = append(landedNodes, node)
			}
			return nil
		})
		js.Global().Call("setTimeout", w2Fn, wave1Dur+pauseMs)
		return
	}

	// Standard payout (1-4 stacks): single crisp cohesive direct slide to felt in front of winner.
	const dur = 360
	const settleMs = 140
	var landedNodes []js.Value
	c.playChipSlide(len(snaps))
	if foundSubPot && !isLastForPot {
		updateSplitSubPot(remAfter)
	}
	hideSubPot()
	for idx, s := range snaps {
		if hideSourceStacks {
			s.srcEl.Get("style").Set("opacity", "0")
		}
		toLeft := toCX + s.relX - s.w/2
		toTop := toCY + s.relY - s.h/2
		var cb func()
		if idx == len(snaps)-1 {
			cb = func() {
				var cleanFn js.Func
				cleanFn = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
					cleanFn.Release()
					for _, n := range landedNodes {
						n.Call("remove")
					}
					if foundSubPot && isLastForPot {
						subPotEl.Get("style").Set("opacity", "0")
					}
					if onDone != nil {
						onDone()
					}
					return nil
				})
				js.Global().Call("setTimeout", cleanFn, settleMs)
			}
		}
		node := c.launchFlyingNodeTo(makeNode(s), s.left, s.top, s.w, s.h, toLeft, toTop, s.zIndex, dur, false, cb)
		landedNodes = append(landedNodes, node)
	}
}

func (c *Client) flyBetSeatToPot(seat int) {
	betEl := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", seat))
	potEl := c.document.Call("getElementById", "pot")
	if !betEl.IsNull() && !betEl.IsUndefined() && betEl.Get("childElementCount").Int() > 0 {
		c.flyClusterDirectly(betEl, potEl, 250, true, nil)
		betEl.Set("textContent", "")
		betEl.Call("removeAttribute", "data-bet-amount")
	}
	if seat >= 0 && seat < model.MaxTableSize {
		c.betAnimGen[seat]++
		c.currentBets[seat] = 0
	}
}

func (c *Client) flySynthClusterTo(amount int, fromCX, fromCY, toCX, toCY float64, zOffset, durationMs int, onDone func()) bool {
	snaps := c.buildSynthClusterSnaps(amount, fromCX, fromCY)
	if len(snaps) == 0 {
		if onDone != nil {
			onDone()
		}
		return false
	}
	for i, s := range snaps {
		toLeft := toCX + s.relX - s.w/2
		toTop := toCY + s.relY - s.h/2
		var cb func()
		if i == len(snaps)-1 {
			cb = onDone
		}
		c.launchFlyingNodeTo(s.cloneEl, s.left, s.top, s.w, s.h, toLeft, toTop, zOffset+s.zIndex, durationMs, true, cb)
	}
	return true
}

func (c *Client) flyAllBetsToPot(gen int, onDone func()) {
	potEl := c.document.Call("getElementById", "pot")
	uncalled := c.pendingUncalled
	c.pendingUncalled = nil

	type activeBetEntry struct {
		seat   int
		betEl  js.Value
		betAmt int
	}
	var activeBets []activeBetEntry
	for i := 0; i < model.MaxTableSize; i++ {
		betEl := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", i))
		// If an incremental bet slide hadn't merged yet, finalize betEl to the full bet before sweeping.
		if c.currentBets[i] > 0 && !betEl.IsNull() && !betEl.IsUndefined() {
			curAttr := betEl.Call("getAttribute", "data-bet-amount")
			if curAttr.IsNull() || curAttr.IsUndefined() || curAttr.String() != strconv.Itoa(c.currentBets[i]) {
				betEl.Set("textContent", "")
				c.renderChipStack(betEl, c.currentBets[i])
				betEl.Call("setAttribute", "data-bet-amount", strconv.Itoa(c.currentBets[i]))
			}
			betEl.Get("style").Set("opacity", "1")
		}
		if !betEl.IsNull() && !betEl.IsUndefined() && betEl.Get("childElementCount").Int() > 0 {
			amt := c.currentBets[i]
			if amt <= 0 {
				if attr := betEl.Call("getAttribute", "data-bet-amount"); !attr.IsNull() && !attr.IsUndefined() {
					amt, _ = strconv.Atoi(attr.String())
				}
			}
			activeBets = append(activeBets, activeBetEntry{seat: i, betEl: betEl, betAmt: amt})
		}
	}

	if uncalled != nil && uncalled.Amount > 0 {
		c.applyUncalledReturnNote(uncalled)
	}

	if len(activeBets) == 0 {
		for i := 0; i < model.MaxTableSize; i++ {
			c.betAnimGen[i]++
			c.currentBets[i] = 0
		}
		if onDone != nil {
			onDone()
		}
		return
	}

	const sweepDur = 260
	const returnDur = 300
	potRect := potEl.Call("getBoundingClientRect")
	potCX := potRect.Get("left").Float() + potRect.Get("width").Float()/2
	potCY := potRect.Get("top").Float() + potRect.Get("height").Float()/2

	// Count total independent flight groups so onDone runs only once every flight has landed.
	totalFlights := 0
	for _, entry := range activeBets {
		if uncalled != nil && uncalled.Amount > 0 && uncalled.SeatIndex == entry.seat {
			if entry.betAmt-uncalled.Amount > 0 {
				totalFlights++
			}
			totalFlights++ // uncalled return flight back to seat
		} else {
			totalFlights++
		}
	}

	c.playChipSlide(totalFlights)
	remaining := totalFlights
	called := false
	finishOne := func() {
		remaining--
		if remaining <= 0 && !called {
			called = true
			if c.handGen == gen && onDone != nil {
				onDone()
			}
		}
	}

	// Launch flights while c.currentBets still holds the true table total for buildSynthClusterSnaps.
	for _, entry := range activeBets {
		if uncalled != nil && uncalled.Amount > 0 && uncalled.SeatIndex == entry.seat {
			canvasEl := entry.betEl.Call("querySelector", ".chip-stack-canvas")
			srcRect := entry.betEl.Call("getBoundingClientRect")
			if !canvasEl.IsNull() && !canvasEl.IsUndefined() {
				cr := canvasEl.Call("getBoundingClientRect")
				if cr.Get("width").Float() > 0 && cr.Get("height").Float() > 0 {
					srcRect = cr
				}
			}
			srcCX := srcRect.Get("left").Float() + srcRect.Get("width").Float()/2
			srcCY := srcRect.Get("top").Float() + srcRect.Get("height").Float()/2

			matched := entry.betAmt - uncalled.Amount
			if matched > 0 {
				c.flySynthClusterTo(matched, srcCX, srcCY, potCX, potCY, 0, sweepDur, finishOne)
			}
			retCX, retCY, ok := c.seatChipPoint(entry.seat, 0.25)
			if ok {
				c.flySynthClusterTo(uncalled.Amount, srcCX, srcCY, retCX, retCY, 25, returnDur, finishOne)
			} else {
				finishOne()
			}
		} else {
			c.flyClusterDirectly(entry.betEl, potEl, sweepDur, false, finishOne)
		}
		entry.betEl.Set("textContent", "")
		entry.betEl.Call("removeAttribute", "data-bet-amount")
	}

	for i := 0; i < model.MaxTableSize; i++ {
		c.betAnimGen[i]++
		c.currentBets[i] = 0
	}
}

func (c *Client) handleTableUpdate(action tableserver.TableAction) {
	if c.table.Table.Standers == nil {
		c.table.Table.Standers = make(map[string]*model.Player)
	}
	switch action.TableActionType {
	case tableserver.Join:
		if action.PlayerName != "" {
			if _, ok := c.table.Table.Standers[action.PlayerName]; !ok {
				np := model.NewPlayerWithFunds(action.PlayerName, c.defaultFunds)
				np.BuyIn = c.defaultFunds
				c.table.Table.Standers[action.PlayerName] = np
			}
			c.logAction(fmt.Sprintf("%s joined the table.", action.PlayerName))
		}
	case tableserver.Leave:
		if action.PlayerName != "" {
			delete(c.table.Table.Standers, action.PlayerName)
			c.logAction(fmt.Sprintf("%s left the table.", action.PlayerName))
		}
	case tableserver.Sit:
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", action.Seat))
		seat.Call("querySelector", ".seat-nameplate").Get("classList").Call("remove", "empty")
		seat.Call("querySelector", ".player_name").Set("textContent", action.PlayerName)
		if action.Amount > 0 {
			seat.Call("querySelector", ".player_funds").Set("textContent", fmt.Sprintf("$%d", action.Amount))
		}
		seat.Call("querySelector", ".sit_down_button").Get("classList").Call("add", "hidden")
		buyIn := action.Amount
		if st, ok := c.table.Table.Standers[action.PlayerName]; ok && st != nil && st.BuyIn > 0 {
			buyIn = st.BuyIn
		}
		sp := model.NewPlayerWithFunds(action.PlayerName, action.Amount)
		sp.BuyIn = buyIn
		c.table.Table.Players[action.Seat] = sp
		c.currentFunds[action.Seat] = action.Amount
		if action.Seat >= 0 && action.Seat < model.MaxTableSize {
			c.fundsRev[action.Seat]++
		}
		delete(c.table.Table.Standers, action.PlayerName)
		if c.player != nil && action.PlayerName == c.player.Name {
			c.myFunds = action.Amount
		}
		c.refreshLeaderUI()
		c.refreshRebuyButton()
	case tableserver.Stand:
		prevFunds := c.defaultFunds
		prevBuyIn := c.defaultFunds
		if action.Seat >= 0 && action.Seat < model.MaxTableSize && c.table.Table.Players[action.Seat] != nil {
			prevFunds = c.table.Table.Players[action.Seat].Funds
			if c.table.Table.Players[action.Seat].BuyIn > 0 {
				prevBuyIn = c.table.Table.Players[action.Seat].BuyIn
			}
		}
		if action.PlayerName != "" {
			st := model.NewPlayerWithFunds(action.PlayerName, prevFunds)
			st.BuyIn = prevBuyIn
			c.table.Table.Standers[action.PlayerName] = st
		}
		c.setSeatStandingPending(action.Seat, false)
		if c.player != nil && action.PlayerName == c.player.Name {
			c.myFunds = prevFunds
			c.pendingStand = false
			c.setShowCardsVisible(false)
			seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", c.player.SeatIndex))
			seat.Call("querySelector", ".seat-nameplate").Get("classList").Call("remove", "current-player")
			c.sitting = false
			c.standButton.Get("classList").Call("add", "hidden")
			c.cancelStandButton.Get("classList").Call("add", "hidden")
			c.leaveTableButton.Get("classList").Call("remove", "hidden")
			for i := 0; i < model.MaxTableSize; i++ {
				sEl := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
				if sEl.Call("querySelector", ".player_name").Get("textContent").String() == "" {
					sEl.Call("querySelector", ".sit_down_button").Get("classList").Call("remove", "hidden")
				}
			}
		}
		if action.Seat >= 0 && action.Seat < model.MaxTableSize {
			c.fundsRev[action.Seat]++
		}
		c.removePlayer(action.Seat, !c.sitting)
		c.refreshLeaderUI()
		c.refreshRebuyButton()
	case tableserver.CancelStand:
		c.setSeatStandingPending(action.Seat, false)
		if c.player != nil && action.PlayerName == c.player.Name {
			c.pendingStand = false
			c.cancelStandButton.Get("classList").Call("add", "hidden")
			if c.sitting {
				c.standButton.Get("classList").Call("remove", "hidden")
			}
			c.logAction("Stand-up request canceled.")
		}
	case tableserver.Start:
		c.table.Playing = true
		c.refreshLeaderUI()
	case tableserver.Pause:
		c.table.Paused = true
		c.clearBetTimerLoop()
		c.logAction("Table paused.")
		c.refreshLeaderUI()
	case tableserver.Unpause:
		c.table.Paused = false
		c.logAction("Table resumed.")
		c.refreshLeaderUI()
	case tableserver.UpdateBlinds:
		c.table.TableConfig.ModelConfig.MinBet = action.Amount
		if !c.table.Playing {
			c.bigBlind = action.Amount
		}
		c.logAction(fmt.Sprintf("Blinds set to $%d/$%d (applies next hand).", action.Amount/2, action.Amount))
		c.refreshTableInfo()
	case tableserver.UpdateBlindSchedule:
		mins := action.Amount
		c.table.TableConfig.BlindIncreaseInterval = time.Duration(mins) * time.Minute
		if mins > 0 {
			c.logAction(fmt.Sprintf("Blind escalation enabled: blinds double every %d min.", mins))
			c.syncBlindTimer(1, c.table.TableConfig.BlindIncreaseInterval)
		} else {
			c.logAction("Blind escalation disabled (cash game mode).")
			c.stopBlindTimer()
		}
		if !c.hostControlsModal.Get("classList").Call("contains", "hidden").Bool() {
			c.syncHostControlsModalState()
		}
	case tableserver.ToggleRebuy:
		c.table.TableConfig.ModelConfig.AllowRebuy = action.Enabled
		if action.Enabled {
			c.logAction("Rebuys enabled by the host.")
		} else {
			c.logAction("Rebuys disabled by the host.")
		}
		c.syncRebuyToggleUI()
		c.refreshRebuyButton()
	case tableserver.ShowCards:
		if len(action.Cards) > 0 {
			c.renderSeatCards(action.Seat, action.Cards)
			c.logAction(fmt.Sprintf("%s shows %s.", action.PlayerName, c.formatCards(action.Cards)))
		}
		if c.player != nil && action.PlayerName == c.player.Name {
			c.setShowCardsVisible(false)
		}
	case tableserver.Kick:
		if c.player != nil && action.PlayerName == c.player.Name {
			if !c.table.Playing {
				c.setLobbyError("You were removed from the table by the host.")
				c.table = tableserver.SerializableTable{}
				if !c.conn.IsUndefined() && !c.conn.IsNull() {
					c.conn.Call("close")
				} else {
					c.showLobby()
				}
				return
			}
			c.logAction("Host requested you stand up after this hand.")
		} else if action.PlayerName != "" {
			if !c.table.Playing {
				delete(c.table.Table.Standers, action.PlayerName)
				c.logAction(fmt.Sprintf("%s was removed by the host.", action.PlayerName))
			} else {
				c.logAction(fmt.Sprintf("%s will stand up after this hand.", action.PlayerName))
			}
		}
	case tableserver.SetChipCount:
		c.logAction(fmt.Sprintf("Chip count for %s updated to $%d.", action.PlayerName, action.Amount))
		if c.player != nil && action.PlayerName == c.player.Name {
			c.myFunds = action.Amount
		}
		if st, ok := c.table.Table.Standers[action.PlayerName]; ok && st != nil {
			delta := action.Amount - st.Funds
			st.Funds = action.Amount
			if st.BuyIn <= 0 {
				st.BuyIn = c.defaultFunds
			}
			st.BuyIn += delta
			if st.BuyIn < 0 {
				st.BuyIn = 0
			}
		}
		for i, p := range c.table.Table.Players {
			if p != nil && p.Name == action.PlayerName {
				delta := action.Amount - p.Funds
				c.table.Table.Players[i].Funds = action.Amount
				if c.table.Table.Players[i].BuyIn <= 0 {
					c.table.Table.Players[i].BuyIn = c.defaultFunds
				}
				c.table.Table.Players[i].BuyIn += delta
				if c.table.Table.Players[i].BuyIn < 0 {
					c.table.Table.Players[i].BuyIn = 0
				}
				c.currentFunds[i] = action.Amount
				c.fundsRev[i]++
				seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
				chipsDiv := seat.Call("querySelector", ".player_funds")
				if action.Amount > 0 {
					chipsDiv.Set("textContent", fmt.Sprintf("$%d", action.Amount))
				} else {
					chipsDiv.Set("textContent", "")
				}
				break
			}
		}
		c.refreshMyStackBadge()
		c.refreshRebuyButton()
	}
}

func (c *Client) handleStateUpdate(stateUpdate tableserver.StateUpdate) {
	if stateUpdate.NewAdmin != "" {
		c.table.AdminName = stateUpdate.NewAdmin
		c.logAction(fmt.Sprintf("★ %s is now the table leader.", stateUpdate.NewAdmin))
		c.refreshLeaderUI()
	}
	if stateUpdate.AutoStood != "" {
		c.setSeatStandingPending(stateUpdate.AutoStoodSeat, true)
		if c.player != nil && stateUpdate.AutoStood == c.player.Name {
			c.pendingStand = true
			c.standButton.Get("classList").Call("add", "hidden")
			c.cancelStandButton.Get("classList").Call("remove", "hidden")
		}
		c.logAction(fmt.Sprintf("%s timed out twice in a row and will stand up after this hand.", stateUpdate.AutoStood))
	}
	if stateUpdate.NewBigBlind > 0 {
		c.table.TableConfig.ModelConfig.MinBet = stateUpdate.NewBigBlind
		c.bigBlind = stateUpdate.NewBigBlind
		c.logAction(fmt.Sprintf("Blinds increased to $%d/$%d (Level %d)!", stateUpdate.NewBigBlind/2, stateUpdate.NewBigBlind, stateUpdate.BlindLevel))
		c.refreshTableInfo()
		c.syncBlindTimer(stateUpdate.BlindLevel, stateUpdate.NextBlindIncreaseIn)
	}
	if stateUpdate.PlayStopped {
		c.handGen++
		c.sweepGen++
		c.sweepingToPot = false
		c.pendingPot = nil
		c.pendingPotFunds = nil
		c.pendingUncalled = nil
		c.table.Playing = false
		c.table.Paused = false
		c.boardCount = 0
		c.currentBet = 0
		c.pendingStand = false
		c.setShowCardsVisible(false)
		c.hideAllBetTimers()
		c.stopBlindTimer()
		c.activeSeats = make(map[int]bool)
		c.clearAllSeatCards()
		c.clearActiveTurn()
		c.clearWinnerHighlights()
		c.clearActionBadges(false)
		c.clearAllBetsDOM()
		for i := 0; i < model.MaxTableSize; i++ {
			c.setSeatStandingPending(i, false)
		}
		c.cancelStandButton.Get("classList").Call("add", "hidden")
		if c.sitting {
			c.standButton.Get("classList").Call("remove", "hidden")
		}
		c.document.Call("getElementById", "community_cards").Set("textContent", "")
		c.document.Call("getElementById", "player_hand").Set("textContent", "")
		c.document.Call("getElementById", "player_controls").Get("classList").Call("add", "hidden")
		c.removeDealerChip()
		c.renderPot(model.Pot{})
		c.refreshLeaderUI()
		c.refreshRebuyButton()
	}
}

func (c *Client) renderSeatCardBacks(seatIndex int) {
	seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seatIndex))
	if seat.IsNull() || seat.IsUndefined() {
		return
	}
	seat.Get("classList").Call("remove", "folded")
	cardsDiv := seat.Call("querySelector", ".seat-cards")
	if cardsDiv.IsNull() || cardsDiv.IsUndefined() {
		return
	}
	cardsDiv.Set("textContent", "")
	for i := 0; i < 2; i++ {
		back := c.document.Call("createElement", "div")
		back.Set("className", "card mini back deal-in")
		back.Get("style").Set("animationDelay", fmt.Sprintf("%dms", i*55))
		cardsDiv.Call("appendChild", back)
	}
}

func (c *Client) setSeatFolded(seatIndex int, folded bool) {
	seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seatIndex))
	if seat.IsNull() || seat.IsUndefined() {
		return
	}
	if folded {
		seat.Get("classList").Call("add", "folded")
		cardsDiv := seat.Call("querySelector", ".seat-cards")
		if !cardsDiv.IsNull() && !cardsDiv.IsUndefined() {
			cardsDiv.Set("textContent", "")
		}
	} else {
		seat.Get("classList").Call("remove", "folded")
	}
}

func (c *Client) renderSeatCards(seatIndex int, cards []poker.Card) {
	if c.revealedSeats[seatIndex] {
		return
	}
	seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", seatIndex))
	if seat.IsNull() || seat.IsUndefined() {
		return
	}
	c.revealedSeats[seatIndex] = true
	seat.Get("classList").Call("remove", "folded")
	cardsDiv := seat.Call("querySelector", ".seat-cards")
	if cardsDiv.IsNull() || cardsDiv.IsUndefined() {
		return
	}
	cardsDiv.Set("textContent", "")
	for idx, card := range cards {
		cardDiv := c.document.Call("createElement", "div")
		cardDiv.Set("className", "card mini flip-in")
		cardDiv.Get("style").Set("animationDelay", fmt.Sprintf("%dms", idx*80))
		if card.Suit() == spade || card.Suit() == club {
			cardDiv.Get("classList").Call("add", "black")
		} else {
			cardDiv.Get("classList").Call("add", "red")
		}
		rankDiv := c.document.Call("createElement", "div")
		rankDiv.Set("textContent", string(strRanks[card.Rank()]))
		suitDiv := c.document.Call("createElement", "div")
		suitDiv.Set("className", "suit")
		suitDiv.Set("textContent", prettySuits[card.Suit()])
		cardDiv.Call("appendChild", rankDiv)
		cardDiv.Call("appendChild", suitDiv)
		cardsDiv.Call("appendChild", cardDiv)
	}
}

func (c *Client) renderRevealedHands(revealed map[int][]poker.Card) {
	for seatIdx, cards := range revealed {
		if len(cards) > 0 {
			c.renderSeatCards(seatIdx, cards)
		}
	}
}

func (c *Client) clearAllSeatCards() {
	c.revealedSeats = make(map[int]bool)
	for i := 0; i < model.MaxTableSize; i++ {
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		if seat.IsNull() || seat.IsUndefined() {
			continue
		}
		seat.Get("classList").Call("remove", "folded")
		cardsDiv := seat.Call("querySelector", ".seat-cards")
		if !cardsDiv.IsNull() && !cardsDiv.IsUndefined() {
			cardsDiv.Set("textContent", "")
		}
	}
}

func (c *Client) removePlayer(s int, showButton bool) {
	if s < 0 || s >= model.MaxTableSize {
		return
	}
	seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", s))
	seat.Get("classList").Call("remove", "folded", "active-turn", "winner-seat")
	nameplate := seat.Call("querySelector", ".seat-nameplate")
	nameplate.Get("classList").Call("add", "empty")
	nameplate.Get("classList").Call("remove", "current-player")
	seat.Call("querySelector", ".leader-star").Get("classList").Call("add", "hidden")
	seat.Call("querySelector", ".player_name").Set("textContent", "")
	seat.Call("querySelector", ".player_funds").Set("textContent", "")
	badge := seat.Call("querySelector", ".action-badge")
	if !badge.IsNull() && !badge.IsUndefined() {
		badge.Set("textContent", "")
		badge.Set("className", "action-badge hidden")
	}
	c.setSeatStandingPending(s, false)
	cardsDiv := seat.Call("querySelector", ".seat-cards")
	if !cardsDiv.IsNull() && !cardsDiv.IsUndefined() {
		cardsDiv.Set("textContent", "")
	}
	playerBet := c.document.Call("getElementById", fmt.Sprintf("player_bet_%d", s))
	playerBet.Set("textContent", "")
	sitButton := seat.Call("querySelector", ".sit_down_button")
	if showButton {
		sitButton.Get("classList").Call("remove", "hidden")
	}
	c.table.Table.Players[s] = nil
	c.currentBets[s] = 0
	c.currentFunds[s] = 0
	delete(c.activeSeats, s)
	delete(c.revealedSeats, s)
}

func (c *Client) renderFullTable(table tableserver.SerializableTable) {
	c.handGen++
	c.sweepGen++
	c.sweepingToPot = false
	c.pendingPot = nil
	c.pendingPotFunds = nil
	c.pendingUncalled = nil
	c.renderedPotAmounts = nil
	c.renderedPotTableTotal = 0
	c.sitting = false
	c.pendingStand = false
	c.boardCount = 0
	c.currentBet = 0
	for i := 0; i < model.MaxTableSize; i++ {
		c.fundsRev[i]++
	}
	c.setShowCardsVisible(false)
	c.hideAllBetTimers()
	c.activeSeats = make(map[int]bool)
	c.clearAllSeatCards()
	c.clearActiveTurn()
	c.clearWinnerHighlights()
	c.clearActionBadges(false)
	c.clearAllBetsDOM()
	c.removeDealerChip()
	c.document.Call("getElementById", "community_cards").Set("textContent", "")
	c.document.Call("getElementById", "player_hand").Set("textContent", "")
	c.document.Call("getElementById", "player_controls").Get("classList").Call("add", "hidden")
	c.standButton.Get("classList").Call("add", "hidden")
	c.cancelStandButton.Get("classList").Call("add", "hidden")
	c.leaveTableButton.Get("classList").Call("remove", "hidden")

	c.myFunds = table.TableConfig.ModelConfig.DefaultFunds
	if c.player != nil {
		if st, ok := table.Table.Standers[c.player.Name]; ok && st != nil {
			c.myFunds = st.Funds
		}
	}

	activeHand := table.Playing && table.Table.Hand != nil && !table.Table.Hand.HandDone
	bets := make([]int, model.MaxTableSize)
	for i, player := range table.Table.Players {
		seatIndex := i
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		nameplate := seat.Call("querySelector", ".seat-nameplate")
		playerName := seat.Call("querySelector", ".player_name")
		nameplate.Get("classList").Call("remove", "current-player")
		c.setSeatStandingPending(i, false)
		sitButton := seat.Call("querySelector", ".sit_down_button")
		sitButton.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
			c.sit(seatIndex)
			return nil
		}))

		if player != nil {
			if activeHand {
				bets[i] = player.BetAmount
			}
			c.currentFunds[i] = player.Funds
			nameplate.Get("classList").Call("remove", "empty")
			playerName.Set("textContent", player.Name)
			sitButton.Get("classList").Call("add", "hidden")
			if player.WantToStandUp {
				c.setSeatStandingPending(i, true)
			}
			if c.player != nil && c.player.Name == player.Name {
				c.sitting = true
				c.player.SeatIndex = i
				c.myFunds = player.Funds
				c.pendingStand = player.WantToStandUp
				nameplate.Get("classList").Call("add", "current-player")
				if activeHand && len(player.Hole) > 0 {
					c.renderHoleCards(player.Hole)
				}
			}
			chipsDiv := seat.Call("querySelector", ".player_funds")
			if player.Funds > 0 {
				chipsDiv.Set("textContent", fmt.Sprintf("$%d", player.Funds))
			} else {
				chipsDiv.Set("textContent", "")
			}
		} else {
			c.currentFunds[i] = 0
			nameplate.Get("classList").Call("add", "empty")
			playerName.Set("textContent", "")
			seat.Call("querySelector", ".player_funds").Set("textContent", "")
			sitButton.Get("classList").Call("remove", "hidden")
		}
	}

	if activeHand {
		for i := 0; i < model.MaxTableSize; i++ {
			c.currentBets[i] = bets[i]
		}
		c.renderPot(table.Table.Hand.Pot)
		c.renderBets(bets, false)
		c.renderCommunityCards(table.Table.Hand.Board)
		if table.Table.Hand.Round != nil {
			c.currentBet = table.Table.Hand.Round.CurrentBet
		}
		if len(table.Table.Hand.ActiveSeats) > 0 {
			for _, seatIdx := range table.Table.Hand.ActiveSeats {
				c.activeSeats[seatIdx] = true
				c.renderSeatCardBacks(seatIdx)
			}
			for i, p := range table.Table.Players {
				if p != nil && !c.activeSeats[i] {
					c.setSeatFolded(i, true)
				}
			}
		}
	} else {
		c.renderPot(model.Pot{})
		c.renderBets(bets, false)
	}
	if table.Playing && table.Table.DealerIndex >= 0 && table.Table.DealerIndex < model.MaxTableSize {
		if dealer := table.Table.Players[table.Table.DealerIndex]; dealer != nil {
			c.renderDealer(dealer.Name)
		}
	}

	if c.sitting {
		if c.pendingStand {
			c.standButton.Get("classList").Call("add", "hidden")
			c.cancelStandButton.Get("classList").Call("remove", "hidden")
		} else {
			c.standButton.Get("classList").Call("remove", "hidden")
			c.cancelStandButton.Get("classList").Call("add", "hidden")
		}
		c.leaveTableButton.Get("classList").Call("add", "hidden")
		for i := 0; i < model.MaxTableSize; i++ {
			seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
			seat.Call("querySelector", ".sit_down_button").Get("classList").Call("add", "hidden")
		}
	}

	if len(table.RevealedHands) > 0 {
		c.renderRevealedHands(table.RevealedHands)
	}
	if table.Playing && table.Table.Hand != nil && table.Table.Hand.BettingDone && !table.Table.Hand.HandDone &&
		c.sitting && c.player != nil && c.activeSeats[c.player.SeatIndex] && !c.revealedSeats[c.player.SeatIndex] {
		c.setShowCardsVisible(true)
	}

	c.syncRebuyToggleUI()
	c.refreshLeaderUI()
	c.refreshRebuyButton()
	if table.Playing && table.TableConfig.BlindIncreaseInterval > 0 {
		c.syncBlindTimer(table.BlindLevel, table.NextBlindIncreaseIn)
	} else {
		c.stopBlindTimer()
	}

	if table.Playing && table.CurrentBetter != "" {
		c.setActiveTurn(table.CurrentSeat)
		if !table.NoTimer && !table.Paused && table.TimeRemaining > 0 {
			c.mutex.Lock()
			c.betTimeRemaining = table.TimeRemaining
			c.betTimeElapsed = table.TimeElapsed
			c.betTimeLastUpdate = time.Now()
			c.mutex.Unlock()
			c.startBetTimer(table.CurrentSeat)
		}
		if c.player != nil && table.CurrentBetter == c.player.Name {
			c.configureBetControls()
			c.document.Call("getElementById", "player_controls").Get("classList").Call("remove", "hidden")
			c.playTurnChime()
		}
	}

	c.scaleTableToViewport()
}

func (c *Client) send(action interface{}) {
	if c.conn.IsUndefined() {
		return
	}
	payload, err := json.Marshal(action)
	if err != nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("Recovered from panic: %v", r)
			c.showLobby()
		}
	}()
	c.conn.Call("send", string(payload))
}

func (c *Client) sit(seat int) {
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, TableName: c.table.Name, Seat: seat},
	})
}

func (c *Client) setChipCount(playerName string) {
	newAmountStr := c.document.Call("getElementById", "new_chip_count_input").Get("value").String()
	c.document.Call("getElementById", "new_chip_count_input").Set("value", "")
	newAmount, err := strconv.Atoi(newAmountStr)
	if err != nil {
		c.hideChipCountModal()
		return
	}
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.SetChipCount, TableName: c.table.Name, PlayerName: playerName, Amount: newAmount},
	})
	c.hideChipCountModal()
}

func (c *Client) showChipCountModal(playerName string) {
	c.document.Call("getElementById", "modal_player_name").Set("textContent", playerName)
	c.chipCountModal.Get("classList").Call("remove", "hidden")

	closeButton := c.chipCountModal.Call("querySelector", ".close-button")
	closeButton.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.hideChipCountModal()
		return nil
	}))

	setButton := c.chipCountModal.Call("querySelector", "#set_chip_count_button")
	setButton.Set("onclick", js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.setChipCount(playerName)
		return nil
	}))
}

func (c *Client) hideChipCountModal() {
	c.chipCountModal.Get("classList").Call("add", "hidden")
}

func (c *Client) allTablePlayersWithFunds() []playerFundEntry {
	seen := make(map[string]bool)
	var list []playerFundEntry
	for i, p := range c.table.Table.Players {
		if p != nil && p.Name != "" && !seen[p.Name] {
			seen[p.Name] = true
			funds := c.currentFunds[i]
			if funds == 0 && p.Funds > 0 {
				funds = p.Funds
			}
			list = append(list, playerFundEntry{Name: p.Name, Funds: funds})
		}
	}
	for name, p := range c.table.Table.Standers {
		if name != "" && !seen[name] {
			seen[name] = true
			funds := c.defaultFunds
			if p != nil {
				funds = p.Funds
			}
			list = append(list, playerFundEntry{Name: name, Funds: funds})
		}
	}
	if c.player != nil && c.player.Name != "" && !seen[c.player.Name] {
		list = append(list, playerFundEntry{Name: c.player.Name, Funds: c.myFunds})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].Name < list[j].Name
	})
	return list
}

func (c *Client) otherTablePlayerNames() []string {
	seen := make(map[string]bool)
	var names []string
	myName := ""
	if c.player != nil {
		myName = c.player.Name
	}
	for _, p := range c.table.Table.Players {
		if p != nil && p.Name != "" && p.Name != myName && !seen[p.Name] {
			seen[p.Name] = true
			names = append(names, p.Name)
		}
	}
	for name := range c.table.Table.Standers {
		if name != "" && name != myName && !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func (c *Client) populateSelect(selectEl js.Value, names []string) {
	selectEl.Set("textContent", "")
	if len(names) == 0 {
		opt := c.document.Call("createElement", "option")
		opt.Set("value", "")
		opt.Set("textContent", "(No other players)")
		selectEl.Call("appendChild", opt)
		return
	}
	for _, name := range names {
		opt := c.document.Call("createElement", "option")
		opt.Set("value", name)
		opt.Set("textContent", name)
		selectEl.Call("appendChild", opt)
	}
}

func (c *Client) syncRebuyToggleUI() {
	cb := c.document.Call("getElementById", "host_allow_rebuy_checkbox")
	status := c.document.Call("getElementById", "host_rebuy_status")
	allow := c.table.TableConfig.ModelConfig.AllowRebuy
	if !cb.IsNull() && !cb.IsUndefined() {
		cb.Set("checked", allow)
	}
	if !status.IsNull() && !status.IsUndefined() {
		if allow {
			status.Set("textContent", "Enabled")
			status.Get("classList").Call("remove", "disabled")
		} else {
			status.Set("textContent", "Disabled")
			status.Get("classList").Call("add", "disabled")
		}
	}
}

func (c *Client) syncHostChipsInputForSelected() {
	sel := c.document.Call("getElementById", "host_chips_select")
	inp := c.document.Call("getElementById", "host_chips_input")
	target := sel.Get("value").String()
	for _, entry := range c.allTablePlayersWithFunds() {
		if entry.Name == target {
			inp.Set("value", entry.Funds)
			return
		}
	}
}

func (c *Client) syncHostControlsModalState() {
	c.syncRebuyToggleUI()

	chipsSel := c.document.Call("getElementById", "host_chips_select")
	prevSelected := chipsSel.Get("value").String()
	chipsSel.Set("textContent", "")
	entries := c.allTablePlayersWithFunds()
	for _, entry := range entries {
		opt := c.document.Call("createElement", "option")
		opt.Set("value", entry.Name)
		opt.Set("textContent", fmt.Sprintf("%s ($%d)", entry.Name, entry.Funds))
		chipsSel.Call("appendChild", opt)
	}
	if prevSelected != "" {
		chipsSel.Set("value", prevSelected)
	}
	c.syncHostChipsInputForSelected()

	canEditChips := !c.table.Playing || c.table.Paused
	setBtn := c.document.Call("getElementById", "host_set_chips_button")
	hint := c.document.Call("getElementById", "host_chips_hint")
	setBtn.Set("disabled", !canEditChips || len(entries) == 0)
	if canEditChips {
		hint.Get("classList").Call("add", "hidden")
	} else {
		hint.Get("classList").Call("remove", "hidden")
	}

	schedSel := c.document.Call("getElementById", "host_blind_schedule_select")
	if !schedSel.IsNull() && !schedSel.IsUndefined() {
		mins := int(c.table.TableConfig.BlindIncreaseInterval / time.Minute)
		schedSel.Set("value", strconv.Itoa(mins))
	}
}

func (c *Client) openHostControls(this js.Value, args []js.Value) interface{} {
	bb := c.table.TableConfig.ModelConfig.MinBet
	if bb <= 0 {
		bb = 20
	}
	c.document.Call("getElementById", "host_big_blind_input").Set("value", bb)
	others := c.otherTablePlayerNames()
	c.populateSelect(c.document.Call("getElementById", "host_transfer_select"), others)
	c.populateSelect(c.document.Call("getElementById", "host_kick_select"), others)
	c.syncHostControlsModalState()
	c.hostControlsModal.Get("classList").Call("remove", "hidden")
	return nil
}

func (c *Client) hideHostControls() {
	c.hostControlsModal.Get("classList").Call("add", "hidden")
}

func (c *Client) submitToggleRebuy(this js.Value, args []js.Value) interface{} {
	enabled := c.document.Call("getElementById", "host_allow_rebuy_checkbox").Get("checked").Bool()
	c.send(gateway.PlayerRequest{
		Type: gateway.TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.ToggleRebuy,
			TableName:       c.table.Name,
			Enabled:         enabled,
		},
	})
	return nil
}

func (c *Client) submitHostSetChips(this js.Value, args []js.Value) interface{} {
	target := c.document.Call("getElementById", "host_chips_select").Get("value").String()
	amount, err := strconv.Atoi(c.document.Call("getElementById", "host_chips_input").Get("value").String())
	if target == "" || err != nil || amount < 0 || amount > 1000000 {
		c.logAction("Chip count must be between 0 and 1000000.")
		return nil
	}
	c.send(gateway.PlayerRequest{
		Type: gateway.TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.SetChipCount,
			TableName:       c.table.Name,
			PlayerName:      target,
			Amount:          amount,
		},
	})
	c.hideHostControls()
	return nil
}

func (c *Client) submitUpdateBlinds(this js.Value, args []js.Value) interface{} {
	bb, err := strconv.Atoi(c.document.Call("getElementById", "host_big_blind_input").Get("value").String())
	if err != nil || bb < 2 || bb > 10000 || bb%2 != 0 {
		c.logAction("Big blind must be an even number between 2 and 10000.")
		return nil
	}
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.UpdateBlinds, TableName: c.table.Name, Amount: bb},
	})
	c.hideHostControls()
	return nil
}

func (c *Client) submitUpdateBlindSchedule(this js.Value, args []js.Value) interface{} {
	sel := c.document.Call("getElementById", "host_blind_schedule_select")
	if sel.IsNull() || sel.IsUndefined() {
		return nil
	}
	mins, err := strconv.Atoi(sel.Get("value").String())
	if err != nil || mins < 0 || mins > 120 {
		c.logAction("Blind escalation interval must be 0 (off) or between 1 and 120 minutes.")
		return nil
	}
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.UpdateBlindSchedule, TableName: c.table.Name, Amount: mins},
	})
	c.hideHostControls()
	return nil
}

func (c *Client) submitTransferAdmin(this js.Value, args []js.Value) interface{} {
	target := c.document.Call("getElementById", "host_transfer_select").Get("value").String()
	if target == "" {
		return nil
	}
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.TransferAdmin, TableName: c.table.Name, PlayerName: target},
	})
	c.hideHostControls()
	return nil
}

func (c *Client) submitKickPlayer(this js.Value, args []js.Value) interface{} {
	target := c.document.Call("getElementById", "host_kick_select").Get("value").String()
	if target == "" {
		return nil
	}
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Kick, TableName: c.table.Name, PlayerName: target},
	})
	c.hideHostControls()
	return nil
}

func (c *Client) copyTextToClipboard(text string) {
	defer func() { _ = recover() }()
	nav := js.Global().Get("navigator")
	clip := nav.Get("clipboard")
	if !clip.IsUndefined() && !clip.IsNull() {
		clip.Call("writeText", text)
		return
	}
	ta := c.document.Call("createElement", "textarea")
	ta.Set("value", text)
	ta.Get("style").Set("position", "fixed")
	ta.Get("style").Set("opacity", "0")
	c.document.Get("body").Call("appendChild", ta)
	ta.Call("select")
	c.document.Call("execCommand", "copy")
	ta.Call("remove")
}

func (c *Client) copyChipCountsCSV(this js.Value, args []js.Value) interface{} {
	seen := make(map[string]bool)
	var rows []model.ChipCountCSVRow
	for i, p := range c.table.Table.Players {
		if p != nil && p.Name != "" && !seen[p.Name] {
			seen[p.Name] = true
			chips := c.currentFunds[i]
			if chips == 0 && p.Funds > 0 {
				chips = p.Funds
			}
			buyIn := p.BuyIn
			if buyIn <= 0 {
				buyIn = c.defaultFunds
			}
			rows = append(rows, model.ChipCountCSVRow{
				Player: p.Name,
				Status: "seated",
				Chips:  chips,
				BuyIn:  buyIn,
			})
		}
	}
	for name, st := range c.table.Table.Standers {
		if name != "" && !seen[name] {
			seen[name] = true
			chips := c.defaultFunds
			buyIn := c.defaultFunds
			if st != nil {
				chips = st.Funds
				if st.BuyIn > 0 {
					buyIn = st.BuyIn
				}
			}
			rows = append(rows, model.ChipCountCSVRow{
				Player: name,
				Status: "standing",
				Chips:  chips,
				BuyIn:  buyIn,
			})
		}
	}
	if c.player != nil && c.player.Name != "" && !seen[c.player.Name] {
		status := "standing"
		if c.sitting {
			status = "seated"
		}
		rows = append(rows, model.ChipCountCSVRow{
			Player: c.player.Name,
			Status: status,
			Chips:  c.myFunds,
			BuyIn:  c.defaultFunds,
		})
	}

	csvText := model.FormatChipCountsCSV(rows)
	c.copyTextToClipboard(csvText)
	c.logAction("Copied chip counts CSV to clipboard.")

	btn := c.document.Call("getElementById", "host_copy_csv_button")
	statusEl := c.document.Call("getElementById", "host_csv_status")
	if !btn.IsNull() && !btn.IsUndefined() {
		btn.Set("textContent", "Copied CSV!")
	}
	if !statusEl.IsNull() && !statusEl.IsUndefined() {
		statusEl.Set("textContent", fmt.Sprintf("Copied %d player(s) to clipboard.", len(rows)))
		statusEl.Get("classList").Call("remove", "hidden")
	}
	var reset js.Func
	reset = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		if !btn.IsNull() && !btn.IsUndefined() {
			btn.Set("textContent", "Copy Chip Counts (CSV)")
		}
		if !statusEl.IsNull() && !statusEl.IsUndefined() {
			statusEl.Get("classList").Call("add", "hidden")
		}
		reset.Release()
		return nil
	})
	js.Global().Call("setTimeout", reset, 2500)
	return nil
}

func (c *Client) rebuy(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Rebuy, TableName: c.table.Name},
	})
	return nil
}

func (c *Client) buildInviteURL() string {
	baseHref := js.Global().Get("location").Get("href").String()
	func() {
		defer func() { _ = recover() }()
		topLoc := js.Global().Get("top").Get("location").Get("href").String()
		if topLoc != "" {
			baseHref = topLoc
		}
	}()
	u := js.Global().Get("URL").New(baseHref)
	u.Get("searchParams").Call("set", "table", c.table.Name)
	return u.Call("toString").String()
}

func (c *Client) copyInviteLink(this js.Value, args []js.Value) interface{} {
	inviteURL := c.buildInviteURL()
	nav := js.Global().Get("navigator")
	clip := nav.Get("clipboard")
	if !clip.IsUndefined() && !clip.IsNull() {
		clip.Call("writeText", inviteURL)
	}
	c.copyInviteButton.Set("textContent", "Copied!")
	c.logAction("Invite link copied: " + inviteURL)
	var reset js.Func
	reset = js.FuncOf(func(this js.Value, args []js.Value) interface{} {
		c.copyInviteButton.Set("textContent", "Invite")
		reset.Release()
		return nil
	})
	js.Global().Call("setTimeout", reset, 2000)
	return nil
}

func (c *Client) stand(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Stand, TableName: c.table.Name}})
	return nil
}

func (c *Client) cancelStand(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.CancelStand, TableName: c.table.Name}})
	return nil
}

func (c *Client) checkOrCall(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.RoundActionT, RoundAction: model.RoundAction{ActionType: c.checkCallAction}})
	return nil
}

func (c *Client) bet(this js.Value, args []js.Value) interface{} {
	betAmount, _ := strconv.Atoi(c.betInput.Get("value").String())
	if betAmount >= c.maxBet && c.maxBet > 0 {
		c.send(gateway.PlayerRequest{Type: gateway.RoundActionT, RoundAction: model.RoundAction{ActionType: model.AllIn}})
		return nil
	}
	c.send(gateway.PlayerRequest{Type: gateway.RoundActionT, RoundAction: model.RoundAction{ActionType: model.Raise, Bet: betAmount}})
	return nil
}

func (c *Client) fold(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.RoundActionT, RoundAction: model.RoundAction{ActionType: model.Fold}})
	return nil
}

func (c *Client) allIn(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.RoundActionT, RoundAction: model.RoundAction{ActionType: model.AllIn}})
	return nil
}

func (c *Client) setShowCardsVisible(visible bool) {
	if c.showCardsButton.IsNull() || c.showCardsButton.IsUndefined() {
		return
	}
	if visible {
		c.showCardsButton.Get("classList").Call("remove", "hidden")
	} else {
		c.showCardsButton.Get("classList").Call("add", "hidden")
	}
}

func (c *Client) showCards(this js.Value, args []js.Value) interface{} {
	c.setShowCardsVisible(false)
	c.send(gateway.PlayerRequest{
		Type:        gateway.TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.ShowCards, TableName: c.table.Name},
	})
	return nil
}

func (c *Client) formatCards(cards []poker.Card) string {
	parts := make([]string, 0, len(cards))
	for _, card := range cards {
		rank := int(card.Rank())
		r := "?"
		if rank >= 0 && rank < len(strRanks) {
			r = string(strRanks[rank])
		}
		parts = append(parts, r+prettySuits[card.Suit()])
	}
	return strings.Join(parts, " ")
}

func (c *Client) start(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Start, TableName: c.table.Name}})
	return nil
}

func (c *Client) pause(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Pause, TableName: c.table.Name}})
	return nil
}

func (c *Client) unpause(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Unpause, TableName: c.table.Name}})
	return nil
}

func (c *Client) leaveTable(this js.Value, args []js.Value) interface{} {
	c.send(gateway.PlayerRequest{Type: gateway.TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Leave}})
	return nil
}

func (c *Client) renderHoleCards(cards []poker.Card) {
	playerHand := c.document.Call("getElementById", "player_hand")
	playerHand.Set("textContent", "")
	for idx, card := range cards {
		el := c.buildCardEl(card)
		el.Get("classList").Call("add", "deal-in")
		el.Get("style").Set("animationDelay", fmt.Sprintf("%dms", idx*70))
		playerHand.Call("appendChild", el)
	}
}

func (c *Client) renderCommunityCards(cards []poker.Card) {
	communityCardsDiv := c.document.Call("getElementById", "community_cards")
	if len(cards) == 0 || len(cards) < c.boardCount {
		communityCardsDiv.Set("textContent", "")
		c.boardCount = 0
	}
	for i := c.boardCount; i < len(cards); i++ {
		el := c.buildCardEl(cards[i])
		el.Get("classList").Call("add", "deal-in")
		el.Get("style").Set("animationDelay", fmt.Sprintf("%dms", (i-c.boardCount)*70))
		communityCardsDiv.Call("appendChild", el)
	}
	c.boardCount = len(cards)
}

func (c *Client) buildCardEl(card poker.Card) js.Value {
	cardDiv := c.document.Call("createElement", "div")
	cardDiv.Set("className", "card")
	if card.Suit() == spade || card.Suit() == club {
		cardDiv.Get("classList").Call("add", "black")
	} else {
		cardDiv.Get("classList").Call("add", "red")
	}
	rankDiv := c.document.Call("createElement", "div")
	rankDiv.Set("textContent", string(strRanks[card.Rank()]))
	suitDiv := c.document.Call("createElement", "div")
	suitDiv.Set("className", "suit")
	suitDiv.Set("textContent", prettySuits[card.Suit()])
	cardDiv.Call("appendChild", rankDiv)
	cardDiv.Call("appendChild", suitDiv)
	return cardDiv
}

func (c *Client) renderPot(pot model.Pot) {
	potDiv := c.document.Call("getElementById", "pot")
	active := pot.ActiveSubPots()
	total := 0
	for _, p := range active {
		total += p.Pot
	}
	// Update c.potTotal BEFORE calling renderChipStack/tableTotalChips so the pot's
	// own chips are included in the denomination/cluster scale on the very first render.
	c.potTotal = total
	tableTotal := c.tableTotalChips()

	// Skip redundant DOM rebuilds (e.g. repeated PotUpdateT across check-arounds or
	// all-in runout streets) when the rendered sub-pots and table scale are unchanged.
	if len(active) == len(c.renderedPotAmounts) && tableTotal == c.renderedPotTableTotal && potDiv.Get("childElementCount").Int() == len(active) {
		same := true
		for i, p := range active {
			if c.renderedPotAmounts[i] != p.Pot {
				same = false
				break
			}
		}
		if same {
			return
		}
	}

	potDiv.Set("textContent", "")
	amounts := make([]int, len(active))
	for potIdx, p := range active {
		amounts[potIdx] = p.Pot
		potChipsDiv := c.document.Call("createElement", "div")
		potChipsDiv.Set("className", "pot-chips")
		potChipsDiv.Call("setAttribute", "data-pot-index", strconv.Itoa(potIdx))
		potChipsDiv.Call("setAttribute", "data-pot-amount", strconv.Itoa(p.Pot))
		c.renderChipStack(potChipsDiv, p.Pot)
		potDiv.Call("appendChild", potChipsDiv)
	}
	c.renderedPotAmounts = amounts
	c.renderedPotTableTotal = tableTotal
}

func (c *Client) renderFunds(funds []int) {
	for i, f := range funds {
		if i >= model.MaxTableSize {
			break
		}
		c.currentFunds[i] = f
		if c.table.Table.Players[i] != nil {
			c.table.Table.Players[i].Funds = f
		}
		if c.player != nil && c.sitting && c.player.SeatIndex == i {
			c.myFunds = f
		}
		seat := c.document.Call("getElementById", fmt.Sprintf("seat_%d", i))
		fundsDiv := seat.Call("querySelector", ".player_funds")
		if f > 0 {
			fundsDiv.Set("textContent", fmt.Sprintf("$%d", f))
		} else {
			fundsDiv.Set("textContent", "")
		}
	}
	c.refreshMyStackBadge()
}
