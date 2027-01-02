package gateway

import (
	"bufio"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	model "github.com/ekotlikoff/gopoker/internal/model/table"
	tableserver "github.com/ekotlikoff/gopoker/internal/server/backend"
	"github.com/gofrs/uuid"
	"github.com/gorilla/websocket"
	opentracing "github.com/opentracing/opentracing-go"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	acceptableRequestPeriodMS   = 50
	maxBurstOfRequests          = 40
	maxTimeToWaitForRateLimiter = 2 * time.Second
	sessionCookieName           = "poker_session_token"
	sessionTTLSeconds           = 1800
	maxJSONBodyBytes            = 4096
	maxNameLength               = 32
	wsMaxMessageBytes           = 16384
	wsWriteWait                 = 10 * time.Second
	wsCloseSuperseded           = 4001
	// Time allowed to read the next pong message from the peer
	pongWait = 30 * time.Second

	// Send pings to peer with this period. Must be less than pongWait
	pingPeriod = (pongWait * 7) / 10
)

// Types of updates that can be sent from a client
const (
	// RoundActionT is the PlayerRequestType corresponding to a RoundAction
	RoundActionT = PlayerRequestType(iota)
	// TableActionT is the PlayerRequestType corresponding to a TableAction
	TableActionT
)

// Types of updates that can be sent to a client
const (
	// RoundActionResponseT is the ServerToPlayerType corresponding to a RoundAction
	RoundActionResponseT = ServerToPlayerType(iota)
	// TableActionResponseT is the ServerToPlayerType corresponding to a TableActionResponse
	TableActionResponseT
	// PlayerUpdateT is the ServerToPlayerType corresponding to a PlayerUpdate
	PlayerUpdateT
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     checkSameOrigin,
}

var (
	sessionCache *TTLMap

	rateLimiter = make(chan time.Time, maxBurstOfRequests)

	//go:embed static
	webStaticFS embed.FS

	gatewayRateLimiterMetric = prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{
			Namespace: "gopoker",
			Subsystem: "gateway",
			Name:      "rate_limiter_length",
			Help:      "Length of the rateLimiter channel.",
		},
		func() float64 {
			return float64(len(rateLimiter))
		},
	)

	gatewaySessionMetric = prometheus.NewGaugeFunc(
		prometheus.GaugeOpts{
			Namespace: "gopoker",
			Subsystem: "gateway",
			Name:      "session_count",
			Help:      "Total number of sessions in the cache.",
		},
		func() float64 {
			if sessionCache == nil {
				return 0
			}
			return float64(sessionCache.Len())
		},
	)

	gatewayResponseMetric = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Namespace: "gopoker",
			Subsystem: "gateway",
			Name:      "request_total",
			Help:      "Total number of requests serviced.",
		},
		[]string{"uri", "method", "status"},
	)

	gatewayResponseDurationMetric = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Namespace: "gopoker",
			Subsystem: "gateway",
			Name:      "request_duration",
			Help:      "Duration of requests serviced.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1,
				2.5, 5, 10},
		},
		[]string{"uri", "method", "status"},
	)
)

func init() {
	sessionCache = NewTTLMap(50, sessionTTLSeconds, 10)
	for i := 0; i < maxBurstOfRequests; i++ {
		rateLimiter <- time.Now()
	}
	prometheus.MustRegister(gatewayResponseMetric)
	prometheus.MustRegister(gatewayResponseDurationMetric)
	prometheus.MustRegister(gatewaySessionMetric)
	prometheus.MustRegister(gatewayRateLimiterMetric)
}

type (
	wsSession struct {
		conn     *websocket.Conn
		stop     chan struct{}
		done     chan struct{}
		stopOnce sync.Once
	}

	// Gateway is the server that serves static files and proxies to the different
	// backends
	Gateway struct {
		TableServer *tableserver.TableServer
		BasePath    string
		Port        int
		connMu      sync.Mutex
		activeConns map[*tableserver.Player]*wsSession
	}

	// Credentials for authentication
	Credentials struct {
		Username string
	}
	// ServerToPlayerType is the type of server to client comm
	ServerToPlayerType int
	// ServerToPlayer wraps the various types of communications that can be sent to the client
	ServerToPlayer struct {
		Type                ServerToPlayerType
		RoundActionResponse tableserver.RoundActionResponse
		TableActionResponse tableserver.TableActionResponse
		PlayerUpdate        *tableserver.PlayerUpdate
	}
	// PlayerRequestType is the type of reqeuest sent from the client.
	PlayerRequestType int
	// PlayerRequest are the requests players send to the client.
	PlayerRequest struct {
		Type        PlayerRequestType
		RoundAction model.RoundAction
		TableAction tableserver.TableAction
	}
)

// Handler constructs the HTTP router for the poker gateway.
func (gw *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	bp := gw.BasePath
	if len(bp) > 0 && (bp[len(bp)-1:] == "/" || bp[0:1] != "/") {
		panic("Invalid gateway base path")
	}
	staticFS, err := fs.Sub(webStaticFS, "static")
	if err != nil {
		panic(fmt.Sprintf("failed to load static filesystem: %v", err))
	}
	fileServer := http.FileServer(http.FS(staticFS))
	if len(bp) > 0 {
		fileServer = http.StripPrefix(bp, fileServer)
	}
	middleware := func(route string, handler http.Handler) http.HandlerFunc {
		return prometheusMiddleware(route, rateLimiterMiddleware(handler))
	}
	mux.Handle(bp+"/", middleware("static", fileServer))
	if len(bp) > 0 {
		mux.Handle(bp, middleware("static", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, bp+"/", http.StatusMovedPermanently)
		})))
	}
	mux.Handle(bp+"/gopokerclient.wasm", middleware("wasm", http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			http.ServeFile(w, r, filepath.Join(os.Getenv("HOME"), "bin", "gopokerclient.wasm"))
		})))
	mux.Handle(bp+"/session", middleware("session", http.HandlerFunc(Session)))
	mux.Handle(bp+"/tables", middleware("tables", http.HandlerFunc(gw.Tables)))
	mux.Handle(bp+"/tables/join", middleware("tables_join", http.HandlerFunc(gw.joinTable)))
	mux.Handle(bp+"/ws", middleware("ws", http.HandlerFunc(gw.Websocket)))
	mux.Handle(bp+"/login", middleware("login", http.HandlerFunc(gw.login)))
	// Prometheus metrics endpoint
	mux.Handle(bp+"/metrics", middleware("metrics", promhttp.Handler()))
	return mux
}

// Serve static files and proxy to the different backends
func (gw *Gateway) Serve() {
	cleanupChan := make(chan struct{})
	setupRateLimiter(cleanupChan)
	server := &http.Server{
		Addr:              "127.0.0.1:" + strconv.Itoa(gw.Port),
		Handler:           gw.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	log.Println("Gateway server listening on 127.0.0.1:" + strconv.Itoa(gw.Port) + " ...")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Println("Gateway server error:", err)
	}
	close(cleanupChan)
}

func setupRateLimiter(cleanupChan chan struct{}) {
	go func() {
		ticker := time.NewTicker(acceptableRequestPeriodMS * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case t := <-ticker.C:
				select {
				case rateLimiter <- t:
				default:
				}
			case <-cleanupChan:
				return
			}
		}
	}()
}

func validateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if len(name) == 0 || len(name) > maxNameLength {
		return "", fmt.Errorf("name must be 1 to %d characters", maxNameLength)
	}
	for _, r := range name {
		if !unicode.IsPrint(r) || r == '<' || r == '>' {
			return "", errors.New("name contains invalid characters")
		}
	}
	return name, nil
}

func checkSameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// Tables handles the /tables endpoint
func (gw *Gateway) Tables(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		gw.getTables(w, r)
	case http.MethodPost:
		gw.createTable(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (gw *Gateway) getTables(w http.ResponseWriter, _ *http.Request) {
	ts := gw.TableServer.GetTables()
	tableSummaries := make([]model.TableSummary, 0, len(ts))
	for name, table := range ts {
		cfg := table.TableConfig()
		tableSummaries = append(tableSummaries, model.TableSummary{
			Name:          name,
			PlayerCount:   table.PlayerCount(),
			StanderCount:  table.StanderCount(),
			IsPlaying:     table.IsPlaying(),
			BigBlind:      cfg.ModelConfig.MinBet,
			StartingChips: cfg.ModelConfig.DefaultFunds,
			HasPassword:   table.HasPassword(),
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(tableSummaries); err != nil {
		log.Println(err)
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func (gw *Gateway) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req struct {
		Username string `json:"username"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	player := getPlayerFromSession(r)

	if player == nil {
		username, err := validateName(req.Username)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sessionToken, err := uuid.NewV4()
		if err != nil {
			http.Error(w, "Failed to generate session token", http.StatusInternalServerError)
			return
		}
		sessionTokenStr := sessionToken.String()
		player = tableserver.NewPlayer(username)
		err = sessionCache.Put(sessionTokenStr, player)
		if errors.Is(err, ErrUsernameTaken) {
			http.Error(w, "Username Taken", http.StatusBadRequest)
			return
		}
		if err != nil {
			http.Error(w, "Failed to store session token in sessionCache", http.StatusInternalServerError)
			return
		}
		cookiePath := gw.BasePath + "/"
		if gw.BasePath == "" {
			cookiePath = "/"
		}
		isSecure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    sessionTokenStr,
			Path:     cookiePath,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   isSecure,
			MaxAge:   sessionTTLSeconds,
			Expires:  time.Now().Add(sessionTTLSeconds * time.Second),
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(map[string]string{"username": player.GetName()}); err != nil {
		log.Println(err)
	}
}

func (gw *Gateway) createTable(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req struct {
		Name                 string `json:"name"`
		BigBlind             int    `json:"big_blind"`
		StartingChips        int    `json:"starting_chips"`
		TimeToBetSeconds     *int   `json:"time_to_bet_seconds"`
		BlindIncreaseMinutes *int   `json:"blind_increase_minutes"`
		AllowRebuy           *bool  `json:"allow_rebuy"`
		Password             string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	player := getPlayerFromSession(r)

	if player == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	if player.GetTable() != nil {
		http.Error(w, "Leave your current table before creating a new one", http.StatusBadRequest)
		return
	}

	tableName, err := validateName(req.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	cfg := tableserver.DefaultTableConfig()
	if req.BigBlind != 0 {
		if req.BigBlind < 2 || req.BigBlind > 10000 || req.BigBlind%2 != 0 {
			http.Error(w, "Big blind must be an even number between 2 and 10000", http.StatusBadRequest)
			return
		}
		cfg.ModelConfig.MinBet = req.BigBlind
	}
	if req.StartingChips != 0 {
		if req.StartingChips < cfg.ModelConfig.MinBet*10 || req.StartingChips > 1000000 {
			http.Error(w, "Starting chips must be between 10x the big blind and 1000000", http.StatusBadRequest)
			return
		}
		cfg.ModelConfig.DefaultFunds = req.StartingChips
	} else if cfg.ModelConfig.DefaultFunds < cfg.ModelConfig.MinBet*10 {
		cfg.ModelConfig.DefaultFunds = min(1000000, cfg.ModelConfig.MinBet*100)
	}
	if req.TimeToBetSeconds != nil {
		secs := *req.TimeToBetSeconds
		if secs == 0 {
			cfg.NoTimer = true
		} else if secs >= 10 && secs <= 120 {
			cfg.NoTimer = false
			cfg.TimeToBet = time.Duration(secs) * time.Second
		} else {
			http.Error(w, "Turn timer must be 0 (no timer) or between 10 and 120 seconds", http.StatusBadRequest)
			return
		}
	}
	if req.BlindIncreaseMinutes != nil {
		mins := *req.BlindIncreaseMinutes
		if mins < 0 || mins > 120 {
			http.Error(w, "Blind increase interval must be 0 (off) or between 1 and 120 minutes", http.StatusBadRequest)
			return
		}
		cfg.BlindIncreaseInterval = time.Duration(mins) * time.Minute
	}
	if req.AllowRebuy != nil {
		cfg.ModelConfig.AllowRebuy = *req.AllowRebuy
	}
	if len(req.Password) > 64 {
		http.Error(w, "Table password must be at most 64 characters", http.StatusBadRequest)
		return
	}

	action := tableserver.CreateTableActionWithConfig(tableName, player, cfg, req.Password)
	gw.TableServer.SendTableAction(action)
	resp := player.GetTableResponse()
	if resp.Err != "" {
		log.Println(resp.Err)
		http.Error(w, resp.Err, http.StatusBadRequest)
		return
	}
	gw.TableServer.SendTableAction(tableserver.JoinTableActionWithPassword(tableName, player, req.Password))
	resp = player.GetTableResponse()
	if resp.Err != "" {
		http.Error(w, resp.Err, http.StatusBadRequest)
		return
	}

	w.WriteHeader(http.StatusCreated)
}

func (gw *Gateway) joinTable(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	var req struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	player := getPlayerFromSession(r)
	if player == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	tableName, err := validateName(req.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Password) > 64 {
		http.Error(w, "Table password must be at most 64 characters", http.StatusBadRequest)
		return
	}

	if cur := player.GetTable(); cur != nil {
		if cur.Name() == tableName {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "Player is already at another table", http.StatusBadRequest)
		return
	}

	gw.TableServer.SendTableAction(tableserver.JoinTableActionWithPassword(tableName, player, req.Password))
	resp := player.GetTableResponse()
	if resp.Err != "" {
		switch {
		case strings.Contains(resp.Err, "password"):
			http.Error(w, resp.Err, http.StatusForbidden)
		case strings.Contains(resp.Err, "does not exist"):
			http.Error(w, resp.Err, http.StatusNotFound)
		default:
			http.Error(w, resp.Err, http.StatusBadRequest)
		}
		return
	}

	w.WriteHeader(http.StatusOK)
}

// Session credit to https://www.sohamkamani.com/blog/2018/03/25/golang-session-authentication/
func Session(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		getSession(w, r)
	} else {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func getSession(w http.ResponseWriter, r *http.Request) {
	tracer := opentracing.GlobalTracer()
	SessionSpan := tracer.StartSpan("GETSession")
	defer SessionSpan.Finish()
	player := GetSession(w, r)
	var currentMatchResponse SessionResponse
	if player == nil {
		return
	} else if player.GetTable() == nil {
		currentMatchResponse = SessionResponse{
			Credentials: Credentials{Username: player.GetName()},
		}
	} else {
		table := player.GetTable()
		currentMatchResponse = SessionResponse{
			Credentials: Credentials{Username: player.GetName()},
			AtTable:     true,
			Table:       table.SerializableTable(player),
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(currentMatchResponse); err != nil {
		log.Println(err)
	}
}

func getPlayerFromSession(r *http.Request) *tableserver.Player {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return nil
	}
	sessionToken := c.Value
	player, err := sessionCache.Get(sessionToken)
	if err != nil {
		return nil
	}
	return player
}

// GetSession credit to https://www.sohamkamani.com/blog/2018/03/25/golang-session-authentication/
func GetSession(w http.ResponseWriter, r *http.Request) *tableserver.Player {
	tracer := opentracing.GlobalTracer()
	getSessionSpan := tracer.StartSpan("GetSession")
	defer getSessionSpan.Finish()
	player := getPlayerFromSession(r)
	if player == nil {
		http.Error(w, "Missing session", http.StatusUnauthorized)
	}
	return player
}

// SessionResponse serializable struct to send client's session
type SessionResponse struct {
	Credentials Credentials
	AtTable     bool
	Table       tableserver.SerializableTable
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

// WriteHeader and record the status for instrumentation
func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Hijack the connection
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return w.ResponseWriter.(http.Hijacker).Hijack()
}

func (s *wsSession) cancel() {
	s.stopOnce.Do(func() {
		close(s.stop)
	})
}

func (gw *Gateway) registerWS(player *tableserver.Player, c *websocket.Conn) (*wsSession, *wsSession) {
	curr := &wsSession{
		conn: c,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	gw.connMu.Lock()
	if gw.activeConns == nil {
		gw.activeConns = make(map[*tableserver.Player]*wsSession)
	}
	prev := gw.activeConns[player]
	gw.activeConns[player] = curr
	gw.connMu.Unlock()
	return curr, prev
}

func (gw *Gateway) unregisterWS(player *tableserver.Player, curr *wsSession) {
	gw.connMu.Lock()
	if gw.activeConns[player] == curr {
		delete(gw.activeConns, player)
	}
	gw.connMu.Unlock()
}

func drainStalePlayerUpdates(player *tableserver.Player) {
	for {
		select {
		case <-player.TableUpdateChan:
		default:
			return
		}
	}
}

// Websocket handles the /ws endpoint
func (gw *Gateway) Websocket(w http.ResponseWriter, r *http.Request) {
	player := GetSession(w, r)
	if player == nil {
		log.Println("No player found for session")
		return
	}
	sessionToken := ""
	if cookie, err := r.Cookie(sessionCookieName); err == nil {
		sessionToken = cookie.Value
	}

	table := strings.TrimSpace(r.URL.Query().Get("table"))
	if table == "" {
		http.Error(w, "Missing table name", http.StatusBadRequest)
		return
	}
	if player.GetTable() != nil && player.GetTable().Name() != table {
		log.Println("Player is already at a table")
		http.Error(w, "Player is already at another table", http.StatusBadRequest)
		return
	}
	if player.GetTable() == nil {
		// If player hasn't already joined the table, do so now.
		gw.TableServer.SendTableAction(tableserver.JoinTableAction(table, player))
		resp := player.GetTableResponse()
		if resp.Err != "" {
			if strings.Contains(resp.Err, "password") {
				http.Error(w, resp.Err, http.StatusForbidden)
			} else {
				http.Error(w, resp.Err, http.StatusNotFound)
			}
			return
		}
	}

	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Println("Upgrade error:", err)
		return
	}
	defer c.Close()

	curr, prev := gw.registerWS(player, c)
	defer func() {
		gw.unregisterWS(player, curr)
		close(curr.done)
	}()

	if prev != nil {
		prev.cancel()
		select {
		case <-prev.done:
		case <-time.After(500 * time.Millisecond):
			_ = prev.conn.Close()
			select {
			case <-prev.done:
			case <-time.After(1500 * time.Millisecond):
			}
		}
	}

	select {
	case <-curr.stop:
		_ = c.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(wsCloseSuperseded, "Connected in another tab"),
			time.Now().Add(time.Second),
		)
		return
	default:
	}

	waitc := make(chan struct{})
	player.ClientConnectToPlayer()
	defer player.ClientDisconnectFromPlayer()

	go readLoop(c, player, gw.TableServer, sessionToken, waitc)
	writeLoop(c, player, sessionToken, waitc, curr.stop)
	_ = c.Close()
	<-waitc
	log.Println("Websocketserver disconnecting from client: " + player.GetName())
}

func writeLoop(c *websocket.Conn, player *tableserver.Player, sessionToken string, waitc <-chan struct{}, stop <-chan struct{}) {
	// Always drop stale buffered updates before taking the FullUpdateT snapshot so
	// normal browser refreshes and transient disconnects never replay old hands/streets.
	drainStalePlayerUpdates(player)
	update, err := player.NewFullUpdate()
	if err != nil {
		log.Println(err)
		return
	}
	_ = c.SetWriteDeadline(time.Now().Add(wsWriteWait))
	if err := c.WriteJSON(ServerToPlayer{Type: PlayerUpdateT, PlayerUpdate: update}); err != nil {
		log.Println("Write error:", err)
		return
	}
	ticker := time.NewTicker(pingPeriod)
	defer ticker.Stop()

	for {
		var update ServerToPlayer
		select {
		case <-stop:
			_ = c.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(wsCloseSuperseded, "Connected in another tab"),
				time.Now().Add(time.Second),
			)
			return
		case <-waitc:
			return
		case u := <-player.TableUpdateChan:
			update.Type = PlayerUpdateT
			update.PlayerUpdate = u
		case u := <-player.RoundResponseChan():
			update.Type = RoundActionResponseT
			update.RoundActionResponse = u
		case u := <-player.TableResponseChan():
			update.Type = TableActionResponseT
			update.TableActionResponse = u
		case <-ticker.C:
			if sessionToken != "" {
				sessionCache.Touch(sessionToken)
			}
			_ = c.SetWriteDeadline(time.Now().Add(wsWriteWait))
			if err := c.WriteMessage(websocket.PingMessage, nil); err != nil {
				log.Println("Write PingMessage error:", err)
				return
			}
			continue
		}

		_ = c.SetWriteDeadline(time.Now().Add(wsWriteWait))
		if err := c.WriteJSON(update); err != nil {
			log.Println("Write error:", err)
			return
		}
	}
}

func isAllowedWSTableAction(t tableserver.TableActionType) bool {
	switch t {
	case tableserver.Sit,
		tableserver.Stand,
		tableserver.Leave,
		tableserver.Start,
		tableserver.Pause,
		tableserver.Unpause,
		tableserver.Refresh,
		tableserver.SetChipCount,
		tableserver.Kick,
		tableserver.TransferAdmin,
		tableserver.UpdateBlinds,
		tableserver.Rebuy,
		tableserver.CancelStand,
		tableserver.ToggleRebuy,
		tableserver.ShowCards,
		tableserver.UpdateBlindSchedule:
		return true
	default:
		return false
	}
}

func readLoop(c *websocket.Conn, player *tableserver.Player, ts *tableserver.TableServer, sessionToken string, waitc chan struct{}) {
	defer close(waitc)
	defer c.Close()
	c.SetReadLimit(wsMaxMessageBytes)
	_ = c.SetReadDeadline(time.Now().Add(pongWait))
	c.SetPongHandler(func(string) error {
		if sessionToken != "" {
			sessionCache.Touch(sessionToken)
		}
		return c.SetReadDeadline(time.Now().Add(pongWait))
	})
	for {
		var req PlayerRequest
		if err := c.ReadJSON(&req); err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("Websocketserver read error: %v", err)
			}
			return
		}
		if sessionToken != "" {
			sessionCache.Touch(sessionToken)
		}
		switch req.Type {
		case RoundActionT:
			player.SendRoundAction(req.RoundAction)
		case TableActionT:
			if !isAllowedWSTableAction(req.TableAction.TableActionType) {
				continue
			}
			if curTable := player.GetTable(); curTable != nil {
				req.TableAction.TableName = curTable.Name()
			}
			ts.SendTableAction(*req.TableAction.SetPlayer(player))
		}
	}
}

// rateLimiterMiddleware handles the request by first blocking until the rate
// limiter says it is acceptable to proceed.
func rateLimiterMiddleware(handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-rateLimiter:
			handler.ServeHTTP(w, r)
		case <-time.After(maxTimeToWaitForRateLimiter):
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}
}

// prometheusMiddleware handles the request by passing it to the real
// handler and creating time series with the request details
func prometheusMiddleware(route string, handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := statusWriter{ResponseWriter: w, status: http.StatusOK}
		handler.ServeHTTP(&sw, r)
		duration := time.Since(start)
		gatewayResponseMetric.WithLabelValues(
			route, r.Method, strconv.Itoa(sw.status)).Inc()
		gatewayResponseDurationMetric.WithLabelValues(route, r.Method,
			strconv.Itoa(sw.status)).Observe(duration.Seconds())
	}
}

// SetQuiet logging
func SetQuiet() {
	log.SetOutput(io.Discard)
}
