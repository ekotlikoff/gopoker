package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chehsunliu/poker"
	model "github.com/ekotlikoff/gopoker/internal/model/table"
	tableserver "github.com/ekotlikoff/gopoker/internal/server/backend"
	"github.com/gorilla/websocket"
)

func newTestGateway(t *testing.T) (*Gateway, *httptest.Server) {
	t.Helper()
	cleanupChan := make(chan struct{})
	setupRateLimiter(cleanupChan)
	t.Cleanup(func() { close(cleanupChan) })

	ts := tableserver.NewTableServer()
	go ts.Serve()
	t.Cleanup(ts.Stop)

	gw := &Gateway{
		TableServer: ts,
		BasePath:    "/poker",
	}
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)
	return gw, srv
}

func loginTestUser(t *testing.T, srv *httptest.Server, username string) *http.Cookie {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/login",
		strings.NewReader(`{"username":"`+username+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("login request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on login for %q, got %d", username, resp.StatusCode)
	}
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || !c.Secure || c.Path != "/poker/" {
				t.Fatalf("session cookie not properly hardened: %+v", c)
			}
			return c
		}
	}
	t.Fatalf("missing %s cookie", sessionCookieName)
	return nil
}

func TestGatewaySecurityAndSessionSerialization(t *testing.T) {
	_, srv := newTestGateway(t)

	// Reject XSS/HTML characters in username
	badReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/login",
		strings.NewReader(`{"username":"<script>alert(1)</script>"}`))
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for HTML username, got %d", badResp.StatusCode)
	}

	aliceCookie := loginTestUser(t, srv, "AliceTest")
	bobCookie := loginTestUser(t, srv, "BobTest")

	// Cross-origin WebSocket upgrade must be rejected
	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"SecTable"}`))
	createReq.AddCookie(aliceCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on createTable, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=SecTable"
	evilHdr := http.Header{}
	evilHdr.Add("Cookie", bobCookie.Name+"="+bobCookie.Value)
	evilHdr.Set("Origin", "https://evil.example")
	_, wsResp, err := websocket.DefaultDialer.Dial(wsURL, evilHdr)
	if err == nil {
		t.Fatal("expected cross-origin WS dial to fail")
	}
	if wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin WS, got %v", wsResp)
	}

	// Same-origin WS dial succeeds for both players
	dial := func(cookie *http.Cookie) *websocket.Conn {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}

	aliceWS := dial(aliceCookie)
	bobWS := dial(bobCookie)

	// Drain initial FullUpdateT
	var initMsg ServerToPlayer
	_ = aliceWS.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := aliceWS.ReadJSON(&initMsg); err != nil {
		t.Fatalf("alice initial read failed: %v", err)
	}
	_ = bobWS.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := bobWS.ReadJSON(&initMsg); err != nil {
		t.Fatalf("bob initial read failed: %v", err)
	}

	// Sending Sit for a non-existent table must not deadlock TableServer
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Sit,
			TableName:       "NoSuchTable",
			Seat:            0,
		},
	})
	// Sending Refresh must not crash the server
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Refresh,
			TableName:       "SecTable",
		},
	})

	// Sit both players at SecTable and start hand
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Sit,
			TableName:       "SecTable",
			Seat:            0,
		},
	})
	_ = bobWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Sit,
			TableName:       "SecTable",
			Seat:            1,
		},
	})

	// Wait briefly for sits to process then start table
	time.Sleep(100 * time.Millisecond)
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Start,
			TableName:       "SecTable",
		},
	})

	// Wait for NewHandUpdateT on Alice's WS
	deadline := time.Now().Add(3 * time.Second)
	gotNewHand := false
	for !gotNewHand {
		_ = aliceWS.SetReadDeadline(deadline)
		var msg ServerToPlayer
		if err := aliceWS.ReadJSON(&msg); err != nil {
			t.Fatalf("waiting for NewHandUpdateT: %v", err)
		}
		if msg.Type == PlayerUpdateT && msg.PlayerUpdate != nil && msg.PlayerUpdate.Type == tableserver.NewHandUpdateT {
			gotNewHand = true
		}
	}

	// GET /poker/session mid-hand must succeed (no *ring.Ring JSON cycle) and hide opponent hole cards
	sessReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/poker/session", nil)
	sessReq.AddCookie(aliceCookie)
	sessResp, err := http.DefaultClient.Do(sessReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sessResp.Body.Close()
	if sessResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on mid-hand GET /poker/session, got %d", sessResp.StatusCode)
	}
	var sr SessionResponse
	if err := json.NewDecoder(sessResp.Body).Decode(&sr); err != nil {
		t.Fatalf("decode mid-hand session failed: %v", err)
	}
	if !sr.AtTable || sr.Table.Table.Players[1] == nil {
		t.Fatalf("expected Alice at table with Bob seated: %+v", sr)
	}
	if len(sr.Table.Table.Players[1].Hole) != 0 {
		t.Fatalf("Bob's hole cards leaked in Alice's session response: %v", sr.Table.Table.Players[1].Hole)
	}
	if len(sr.Table.Table.Players[0].Hole) != 2 {
		t.Fatalf("expected Alice's own 2 hole cards, got %v", sr.Table.Table.Players[0].Hole)
	}

	// Verify negative seat index is rejected safely
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Sit,
			TableName:       "SecTable",
			Seat:            -1,
		},
	})
	deadline2 := time.Now().Add(2 * time.Second)
	gotBadSeatErr := false
	for !gotBadSeatErr {
		_ = aliceWS.SetReadDeadline(deadline2)
		var msg ServerToPlayer
		if err := aliceWS.ReadJSON(&msg); err != nil {
			t.Fatalf("waiting for negative seat error response: %v", err)
		}
		if msg.Type == TableActionResponseT && msg.TableActionResponse.TableAction.Seat == -1 {
			if msg.TableActionResponse.Err == "" {
				t.Fatal("expected error for negative seat index")
			}
			gotBadSeatErr = true
		}
	}
	_ = aliceWS.Close()
	_ = bobWS.Close()
	srv.Close()
}

func TestAdversarialRegressionProtections(t *testing.T) {
	// 1. Invalid ActionType must return an error (no free calls)
	tbl := model.NewTableWithConfig(model.DefaultConfig())
	p1 := model.NewPlayerWithFunds("P1", 1000)
	p2 := model.NewPlayerWithFunds("P2", 1000)
	if err := tbl.Join(p1); err != nil {
		t.Fatal(err)
	}
	if err := tbl.Join(p2); err != nil {
		t.Fatal(err)
	}
	if err := tbl.SitDown(p1, 0); err != nil {
		t.Fatal(err)
	}
	if err := tbl.SitDown(p2, 1); err != nil {
		t.Fatal(err)
	}
	// Standing player cannot kick Seat 0 via StandNow
	p3 := model.NewPlayerWithFunds("Stander", 1000)
	if err := tbl.Join(p3); err != nil {
		t.Fatal(err)
	}
	if err := p3.StandNow(); err == nil {
		t.Fatal("standing player must not be able to StandNow and evict Seat 0")
	}
	if tbl.Players[0] != p1 {
		t.Fatal("Seat 0 player was evicted by standing player")
	}
	// Seated player cannot re-Join to refill chips
	if err := tbl.Join(p1); err == nil {
		t.Fatal("seated player must not be able to Join again")
	}
	if err := tbl.NewHand(); err != nil {
		t.Fatal(err)
	}
	if err := tbl.StartHand(); err != nil {
		t.Fatal(err)
	}
	cur := tbl.CurrentBetter()
	if err := tbl.HandlePlayerAction(cur, model.RoundAction{ActionType: model.ActionType(99)}, false); err == nil {
		t.Fatal("expected invalid ActionType(99) to be rejected")
	}

	// 2. Empty table is garbage collected when last player leaves
	gw, srv := newTestGateway(t)
	cookie := loginTestUser(t, srv, "LeaverUser")
	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"TempTable"}`))
	createReq.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(gw.TableServer.GetTables()) != 1 {
		t.Fatalf("expected 1 table, got %d", len(gw.TableServer.GetTables()))
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=TempTable"
	hdr := http.Header{}
	hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
	hdr.Set("Origin", srv.URL)
	ws, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
	if err != nil {
		t.Fatalf("WS dial failed: %v", err)
	}
	var initMsg ServerToPlayer
	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := ws.ReadJSON(&initMsg); err != nil {
		t.Fatal(err)
	}
	_ = ws.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Leave},
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(gw.TableServer.GetTables()) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = ws.Close()
	srv.Close()
	if len(gw.TableServer.GetTables()) != 0 {
		t.Fatalf("expected empty table to be garbage-collected on Leave, got %d", len(gw.TableServer.GetTables()))
	}
}

func TestCustomConfigPasswordAndHostControls(t *testing.T) {
	_, srv := newTestGateway(t)

	aliceCookie := loginTestUser(t, srv, "AliceLeader")
	bobCookie := loginTestUser(t, srv, "BobLeader")
	charlieCookie := loginTestUser(t, srv, "CharlieKick")

	// Reject odd big blind
	badBBReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"BadBB","big_blind":15}`))
	badBBReq.AddCookie(aliceCookie)
	badBBResp, err := http.DefaultClient.Do(badBBReq)
	if err != nil {
		t.Fatal(err)
	}
	badBBResp.Body.Close()
	if badBBResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for odd big blind, got %d", badBBResp.StatusCode)
	}

	// Reject too-small starting stack (< 10x BB)
	badStackReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"BadStack","big_blind":40,"starting_chips":200}`))
	badStackReq.AddCookie(aliceCookie)
	badStackResp, err := http.DefaultClient.Do(badStackReq)
	if err != nil {
		t.Fatal(err)
	}
	badStackResp.Body.Close()
	if badStackResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for too-small starting stack, got %d", badStackResp.StatusCode)
	}

	// Create password-protected table with custom blinds, stack, and NoTimer
	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"PrivateRoom","big_blind":40,"starting_chips":4000,"time_to_bet_seconds":0,"password":"secret123"}`))
	createReq.AddCookie(aliceCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on createTable, got %d", createResp.StatusCode)
	}

	// Verify /poker/tables exposes BigBlind, StartingChips, and HasPassword
	listResp, err := http.Get(srv.URL + "/poker/tables")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	var summaries []model.TableSummary
	if err := json.NewDecoder(listResp.Body).Decode(&summaries); err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].BigBlind != 40 || summaries[0].StartingChips != 4000 || !summaries[0].HasPassword {
		t.Fatalf("unexpected table summary: %+v", summaries)
	}

	// Direct WS join without password must fail with 403
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=PrivateRoom"
	bobHdr := http.Header{}
	bobHdr.Add("Cookie", bobCookie.Name+"="+bobCookie.Value)
	bobHdr.Set("Origin", srv.URL)
	if _, wsResp, err := websocket.DefaultDialer.Dial(wsURL, bobHdr); err == nil || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on passwordless direct WS dial, err=%v resp=%v", err, wsResp)
	}

	// POST /poker/tables/join with wrong password must fail with 403
	wrongJoinReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables/join",
		strings.NewReader(`{"name":"PrivateRoom","password":"wrong"}`))
	wrongJoinReq.AddCookie(bobCookie)
	wrongJoinResp, err := http.DefaultClient.Do(wrongJoinReq)
	if err != nil {
		t.Fatal(err)
	}
	wrongJoinResp.Body.Close()
	if wrongJoinResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for wrong password, got %d", wrongJoinResp.StatusCode)
	}

	// POST /poker/tables/join with correct password succeeds for Bob and Charlie
	joinWithPw := func(cookie *http.Cookie) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables/join",
			strings.NewReader(`{"name":"PrivateRoom","password":"secret123"}`))
		req.AddCookie(cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 on password join, got %d", resp.StatusCode)
		}
	}
	joinWithPw(bobCookie)
	joinWithPw(charlieCookie)

	dial := func(cookie *http.Cookie) *websocket.Conn {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c
	}

	aliceWS := dial(aliceCookie)
	bobWS := dial(bobCookie)
	charlieWS := dial(charlieCookie)

	waitFor := func(ws *websocket.Conn, desc string, pred func(ServerToPlayer) bool) ServerToPlayer {
		deadline := time.Now().Add(6 * time.Second)
		for {
			_ = ws.SetReadDeadline(deadline)
			var msg ServerToPlayer
			if err := ws.ReadJSON(&msg); err != nil {
				t.Fatalf("timed out waiting for %s: %v", desc, err)
			}
			if pred(msg) {
				return msg
			}
		}
	}

	// 1. Alice transfers leadership to Bob -> Bob immediately receives NewAdmin StateUpdate
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.TransferAdmin,
			PlayerName:      "BobLeader",
		},
	})
	waitFor(bobWS, "NewAdmin=BobLeader", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.StateUpdateT &&
			m.PlayerUpdate.StateUpdate.NewAdmin == "BobLeader"
	})

	// 2. Bob (new leader) updates blinds to 60 -> Alice receives UpdateBlinds broadcast
	_ = bobWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.UpdateBlinds,
			Amount:          60,
		},
	})
	waitFor(aliceWS, "UpdateBlinds=60", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.UpdateBlinds &&
			m.PlayerUpdate.TableAction.Amount == 60
	})

	// 3. Bob kicks Charlie (standing) -> Charlie receives Kick notification
	_ = bobWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Kick,
			PlayerName:      "CharlieKick",
		},
	})
	waitFor(charlieWS, "Charlie Kick", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.Kick &&
			m.PlayerUpdate.TableAction.PlayerName == "CharlieKick"
	})
	_ = charlieWS.Close()

	// 4. Bob leaves -> Alice automatically promoted and immediately receives NewAdmin StateUpdate
	_ = bobWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.Leave,
		},
	})
	waitFor(aliceWS, "NewAdmin=AliceLeader on Leave", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.StateUpdateT &&
			m.PlayerUpdate.StateUpdate.NewAdmin == "AliceLeader"
	})
	_ = bobWS.Close()

	// 5. Dave joins, Alice & Dave sit and start a hand; verify ActiveSeats, NoTimer, Winner.PotIndex, and Rebuy
	daveCookie := loginTestUser(t, srv, "DavePlay")
	joinWithPw(daveCookie)
	daveWS := dial(daveCookie)

	_ = aliceWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 0},
	})
	_ = daveWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 1},
	})
	time.Sleep(80 * time.Millisecond)

	_ = aliceWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Start},
	})

	nh := waitFor(aliceWS, "NewHandUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.NewHandUpdateT
	})
	if nh.PlayerUpdate.BigBlind != 60 {
		t.Fatalf("expected updated BigBlind 60, got %d", nh.PlayerUpdate.BigBlind)
	}
	if len(nh.PlayerUpdate.ActiveSeats) != 2 {
		t.Fatalf("expected 2 ActiveSeats, got %v", nh.PlayerUpdate.ActiveSeats)
	}

	betUpd := waitFor(aliceWS, "BetUpdateT with NoTimer", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.BetUpdateT
	})
	if !betUpd.PlayerUpdate.NoTimer {
		t.Fatalf("expected NoTimer=true in BetUpdateT")
	}

	// Fold whoever is acting to finish the hand
	actingWS := aliceWS
	if betUpd.PlayerUpdate.CurrentBetter == "DavePlay" {
		actingWS = daveWS
	}
	_ = actingWS.WriteJSON(PlayerRequest{
		Type:        RoundActionT,
		RoundAction: model.RoundAction{ActionType: model.Fold},
	})

	ho := waitFor(aliceWS, "HandOverUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.HandOverUpdateT
	})
	if len(ho.PlayerUpdate.Winners) == 0 || ho.PlayerUpdate.Winners[0].PotIndex != 0 {
		t.Fatalf("expected winner with PotIndex 0, got %+v", ho.PlayerUpdate.Winners)
	}

	// Stand the losing player, wait for PlayStopped, then test Rebuy back to 4000
	_ = actingWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Stand},
	})
	waitFor(actingWS, "PlayStopped after stand", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.StateUpdateT &&
			m.PlayerUpdate.StateUpdate.PlayStopped
	})
	_ = actingWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.Rebuy},
	})
	rebuyMsg := waitFor(actingWS, "Rebuy SetChipCount=4000", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.SetChipCount &&
			m.PlayerUpdate.TableAction.Amount == 4000
	})
	if rebuyMsg.PlayerUpdate.TableAction.Amount != 4000 {
		t.Fatalf("expected rebuy to 4000, got %d", rebuyMsg.PlayerUpdate.TableAction.Amount)
	}

	_ = aliceWS.Close()
	_ = daveWS.Close()
	srv.Close()
}

func TestRebuyTogglePreGameChipsAndCancelStand(t *testing.T) {
	_, srv := newTestGateway(t)

	hostCookie := loginTestUser(t, srv, "HostChips")
	guestCookie := loginTestUser(t, srv, "GuestChips")

	// Create table with rebuys disabled initially
	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"ToggleRoom","big_blind":20,"starting_chips":2000,"allow_rebuy":false}`))
	createReq.AddCookie(hostCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on createTable, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=ToggleRoom"
	dial := func(cookie *http.Cookie) (*websocket.Conn, ServerToPlayer) {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c, initMsg
	}

	waitFor := func(ws *websocket.Conn, desc string, pred func(ServerToPlayer) bool) ServerToPlayer {
		deadline := time.Now().Add(3 * time.Second)
		for {
			_ = ws.SetReadDeadline(deadline)
			var msg ServerToPlayer
			if err := ws.ReadJSON(&msg); err != nil {
				t.Fatalf("timed out waiting for %s: %v", desc, err)
			}
			if pred(msg) {
				return msg
			}
		}
	}

	hostWS, initHost := dial(hostCookie)
	if initHost.PlayerUpdate.Table.TableConfig.ModelConfig.AllowRebuy {
		t.Fatal("expected AllowRebuy=false in initial FullUpdate")
	}
	guestWS, _ := dial(guestCookie)

	_ = hostWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 0}})
	_ = guestWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 1}})
	time.Sleep(80 * time.Millisecond)

	// 1. Host edits guest chip count PRE-GAME (before Start) -> succeeds!
	_ = hostWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.SetChipCount,
			PlayerName:      "GuestChips",
			Amount:          500,
		},
	})
	waitFor(guestWS, "pre-game SetChipCount=500", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.SetChipCount &&
			m.PlayerUpdate.TableAction.Amount == 500
	})

	// 2. Guest attempts Rebuy while AllowRebuy=false -> rejected!
	_ = guestWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Rebuy}})
	rebuyErr := waitFor(guestWS, "Rebuy error when disabled", func(m ServerToPlayer) bool {
		return m.Type == TableActionResponseT && m.TableActionResponse.TableAction.TableActionType == tableserver.Rebuy
	})
	if rebuyErr.TableActionResponse.Err == "" {
		t.Fatal("expected error when rebuying with AllowRebuy=false")
	}

	// 3. Host enables rebuys via ToggleRebuy -> guest receives ToggleRebuy and can now rebuy to 2000
	_ = hostWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.ToggleRebuy, Enabled: true},
	})
	waitFor(guestWS, "ToggleRebuy=true", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.ToggleRebuy &&
			m.PlayerUpdate.TableAction.Enabled
	})

	_ = guestWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Rebuy}})
	waitFor(guestWS, "Rebuy SetChipCount=2000", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.SetChipCount &&
			m.PlayerUpdate.TableAction.Amount == 2000
	})

	// 4. Start hand, guest clicks Stand (pending), then CancelStand
	_ = hostWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Start}})
	waitFor(guestWS, "NewHandUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.NewHandUpdateT
	})

	_ = guestWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Stand}})
	standResp := waitFor(guestWS, "pending Stand response", func(m ServerToPlayer) bool {
		return m.Type == TableActionResponseT && m.TableActionResponse.TableAction.TableActionType == tableserver.Stand
	})
	if !standResp.TableActionResponse.TableAction.Enabled {
		t.Fatal("expected mid-hand Stand response to have Enabled=true (pending)")
	}

	_ = guestWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.CancelStand}})
	waitFor(hostWS, "CancelStand broadcast", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.CancelStand &&
			m.PlayerUpdate.TableAction.PlayerName == "GuestChips"
	})

	_ = hostWS.Close()
	_ = guestWS.Close()
	srv.Close()
}

func TestSecondTabSupersedesFirstWithoutSplittingUpdates(t *testing.T) {
	_, srv := newTestGateway(t)

	aliceCookie := loginTestUser(t, srv, "MultiTabAlice")
	bobCookie := loginTestUser(t, srv, "MultiTabBob")

	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"TabGuardRoom"}`))
	createReq.AddCookie(aliceCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on createTable, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=TabGuardRoom"
	dial := func(cookie *http.Cookie) *websocket.Conn {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c
	}

	// Tab 1 connects for Alice
	tab1 := dial(aliceCookie)

	// Tab 2 connects for the same Alice session -> must supersede Tab 1 with close code 4001
	tab2 := dial(aliceCookie)

	_ = tab1.SetReadDeadline(time.Now().Add(2 * time.Second))
	var closeErr error
	for {
		var dummy ServerToPlayer
		if err := tab1.ReadJSON(&dummy); err != nil {
			closeErr = err
			break
		}
	}
	if !websocket.IsCloseError(closeErr, wsCloseSuperseded) {
		t.Fatalf("expected Tab 1 close code %d, got err: %v", wsCloseSuperseded, closeErr)
	}

	// Subsequent events (Bob joining & Alice sitting & chip edits) must ALL arrive on Tab 2 without splitting
	bobWS := dial(bobCookie)
	_ = tab2.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 0}})
	_ = tab2.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.SetChipCount,
			PlayerName:      "MultiTabAlice",
			Amount:          3333,
		},
	})

	deadline := time.Now().Add(3 * time.Second)
	gotSit := false
	gotChips := false
	for !gotSit || !gotChips {
		_ = tab2.SetReadDeadline(deadline)
		var msg ServerToPlayer
		if err := tab2.ReadJSON(&msg); err != nil {
			t.Fatalf("Tab 2 missed expected updates (gotSit=%v gotChips=%v): %v", gotSit, gotChips, err)
		}
		if msg.Type == PlayerUpdateT && msg.PlayerUpdate != nil && msg.PlayerUpdate.Type == tableserver.TableUpdateT {
			switch msg.PlayerUpdate.TableAction.TableActionType {
			case tableserver.Sit:
				if msg.PlayerUpdate.TableAction.PlayerName == "MultiTabAlice" {
					gotSit = true
				}
			case tableserver.SetChipCount:
				if msg.PlayerUpdate.TableAction.Amount == 3333 {
					gotChips = true
				}
			}
		}
	}

	_ = tab1.Close()
	_ = tab2.Close()
	_ = bobWS.Close()
	srv.Close()
}

func TestMidTurnTakeoverRestoresTurnAndAllowsAction(t *testing.T) {
	_, srv := newTestGateway(t)

	aliceCookie := loginTestUser(t, srv, "TurnAlice")
	bobCookie := loginTestUser(t, srv, "TurnBob")

	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"MidTurnRoom"}`))
	createReq.AddCookie(aliceCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=MidTurnRoom"
	dial := func(cookie *http.Cookie) (*websocket.Conn, ServerToPlayer) {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c, initMsg
	}

	aliceWS1, _ := dial(aliceCookie)
	bobWS, _ := dial(bobCookie)

	_ = aliceWS1.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 0}})
	_ = bobWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 1}})
	time.Sleep(80 * time.Millisecond)

	_ = aliceWS1.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Start}})

	// Wait for BetUpdateT to know who is acting right now
	var actingName string
	var actingCookie *http.Cookie
	deadline := time.Now().Add(3 * time.Second)
	for actingName == "" {
		_ = aliceWS1.SetReadDeadline(deadline)
		var msg ServerToPlayer
		if err := aliceWS1.ReadJSON(&msg); err != nil {
			t.Fatalf("waiting for BetUpdateT: %v", err)
		}
		if msg.Type == PlayerUpdateT && msg.PlayerUpdate != nil && msg.PlayerUpdate.Type == tableserver.BetUpdateT {
			actingName = msg.PlayerUpdate.CurrentBetter
		}
	}
	if actingName == "TurnAlice" {
		actingCookie = aliceCookie
	} else {
		actingCookie = bobCookie
	}

	// Now open Tab 2 for the CURRENTLY ACTING player mid-turn!
	tab2, fullUpd := dial(actingCookie)
	if fullUpd.Type != PlayerUpdateT || fullUpd.PlayerUpdate == nil || fullUpd.PlayerUpdate.Type != tableserver.FullUpdateT {
		t.Fatalf("expected FullUpdateT on Tab 2, got %+v", fullUpd)
	}
	st := fullUpd.PlayerUpdate.Table
	if st.CurrentBetter != actingName {
		t.Fatalf("expected FullUpdateT.CurrentBetter=%q, got %q", actingName, st.CurrentBetter)
	}
	if st.TimeRemaining <= 0 {
		t.Fatalf("expected FullUpdateT.TimeRemaining > 0, got %v", st.TimeRemaining)
	}

	// Verify Tab 2 can act immediately (Call) and receives a clean RoundActionResponse!
	_ = tab2.WriteJSON(PlayerRequest{
		Type:        RoundActionT,
		RoundAction: model.RoundAction{ActionType: model.Call},
	})
	gotResp := false
	deadline2 := time.Now().Add(3 * time.Second)
	for !gotResp {
		_ = tab2.SetReadDeadline(deadline2)
		var msg ServerToPlayer
		if err := tab2.ReadJSON(&msg); err != nil {
			t.Fatalf("waiting for RoundActionResponse on Tab 2: %v", err)
		}
		if msg.Type == RoundActionResponseT {
			if msg.RoundActionResponse.Err != "" {
				t.Fatalf("unexpected RoundActionResponse error on Tab 2: %s", msg.RoundActionResponse.Err)
			}
			gotResp = true
		}
	}

	_ = aliceWS1.Close()
	_ = bobWS.Close()
	_ = tab2.Close()
	srv.Close()
}

func TestOptionalShowCardsAllInAndFoldWin(t *testing.T) {
	_, srv := newTestGateway(t)

	aliceCookie := loginTestUser(t, srv, "ShowAlice")
	bobCookie := loginTestUser(t, srv, "ShowBob")

	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"ShowRoom","big_blind":20,"starting_chips":2000,"time_to_bet_seconds":0}`))
	createReq.AddCookie(aliceCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=ShowRoom"
	dial := func(cookie *http.Cookie) *websocket.Conn {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c
	}

	waitFor := func(ws *websocket.Conn, desc string, pred func(ServerToPlayer) bool) ServerToPlayer {
		deadline := time.Now().Add(5 * time.Second)
		for {
			_ = ws.SetReadDeadline(deadline)
			var msg ServerToPlayer
			if err := ws.ReadJSON(&msg); err != nil {
				t.Fatalf("timed out waiting for %s: %v", desc, err)
			}
			if pred(msg) {
				return msg
			}
		}
	}

	aliceWS := dial(aliceCookie)
	bobWS := dial(bobCookie)

	_ = aliceWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 0}})
	_ = bobWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 1}})
	time.Sleep(80 * time.Millisecond)

	// Give Alice a shorter stack ($500 vs Bob's $2000) so Bob is NOT all-in when calling Alice's shove.
	_ = aliceWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.SetChipCount,
			PlayerName:      "ShowAlice",
			Amount:          500,
		},
	})
	waitFor(bobWS, "Alice SetChipCount=500", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.SetChipCount &&
			m.PlayerUpdate.TableAction.Amount == 500
	})

	_ = aliceWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Start}})

	aliceNH := waitFor(aliceWS, "Alice NewHand 1", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.NewHandUpdateT
	})
	bobNH := waitFor(bobWS, "Bob NewHand 1", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.NewHandUpdateT
	})
	aliceHole1 := aliceNH.PlayerUpdate.Hole
	bobHole1 := bobNH.PlayerUpdate.Hole
	if len(aliceHole1) != 2 || len(bobHole1) != 2 {
		t.Fatalf("expected 2 hole cards each, got %d and %d", len(aliceHole1), len(bobHole1))
	}

	// Mid-betting ShowCards must be rejected.
	_ = bobWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.ShowCards}})
	midBetErr := waitFor(bobWS, "mid-betting ShowCards error", func(m ServerToPlayer) bool {
		return m.Type == TableActionResponseT && m.TableActionResponse.TableAction.TableActionType == tableserver.ShowCards
	})
	if midBetErr.TableActionResponse.Err == "" {
		t.Fatal("expected error when calling ShowCards during active betting")
	}

	// Drive hand 1 into Alice all-in ($500) called by Bob ($500, leaving Bob with $1500).
	bet1 := waitFor(aliceWS, "first BetUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.BetUpdateT
	})
	if bet1.PlayerUpdate.CurrentBetter == "ShowBob" {
		// Bob limps, Alice shoves All-In, Bob calls.
		_ = bobWS.WriteJSON(PlayerRequest{Type: RoundActionT, RoundAction: model.RoundAction{ActionType: model.Call}})
		waitFor(aliceWS, "Alice BetUpdateT", func(m ServerToPlayer) bool {
			return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
				m.PlayerUpdate.Type == tableserver.BetUpdateT && m.PlayerUpdate.CurrentBetter == "ShowAlice"
		})
	}
	_ = aliceWS.WriteJSON(PlayerRequest{Type: RoundActionT, RoundAction: model.RoundAction{ActionType: model.AllIn}})
	waitFor(bobWS, "Bob BetUpdateT facing AllIn", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.BetUpdateT && m.PlayerUpdate.CurrentBetter == "ShowBob"
	})
	_ = bobWS.WriteJSON(PlayerRequest{Type: RoundActionT, RoundAction: model.RoundAction{ActionType: model.Call}})

	// RoundUpdateT closing betting must set BettingDone=true and reveal ONLY Alice (seat 0), NOT Bob (seat 1).
	closingRound := waitFor(aliceWS, "all-in closing RoundUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.RoundUpdateT && m.PlayerUpdate.BettingDone
	})
	if len(closingRound.PlayerUpdate.RevealedHands) != 1 {
		t.Fatalf("expected only 1 auto-revealed hand (all-in Alice), got %+v", closingRound.PlayerUpdate.RevealedHands)
	}
	if _, ok := closingRound.PlayerUpdate.RevealedHands[0]; !ok {
		t.Fatalf("expected Alice (seat 0) to be auto-revealed, got %+v", closingRound.PlayerUpdate.RevealedHands)
	}
	if _, bobExposed := closingRound.PlayerUpdate.RevealedHands[1]; bobExposed {
		t.Fatalf("expected non-all-in caller Bob (seat 1) to stay hidden, got %+v", closingRound.PlayerUpdate.RevealedHands)
	}

	// Alice (already auto-revealed) cannot spam ShowCards.
	_ = aliceWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.ShowCards}})
	dupAliceErr := waitFor(aliceWS, "all-in Alice duplicate ShowCards error", func(m ServerToPlayer) bool {
		return m.Type == TableActionResponseT && m.TableActionResponse.TableAction.TableActionType == tableserver.ShowCards
	})
	if dupAliceErr.TableActionResponse.Err == "" {
		t.Fatal("expected error when already-revealed all-in player calls ShowCards")
	}

	// Non-all-in caller Bob optionally clicks ShowCards during the runout (passing spoofed cards to verify server ignores them).
	spoofed := []poker.Card{poker.NewCard("As"), poker.NewCard("Ah")}
	_ = bobWS.WriteJSON(PlayerRequest{
		Type: TableActionT,
		TableAction: tableserver.TableAction{
			TableActionType: tableserver.ShowCards,
			Cards:           spoofed,
		},
	})
	bobShowBroadcast := waitFor(aliceWS, "Bob optional ShowCards broadcast", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.ShowCards &&
			m.PlayerUpdate.TableAction.PlayerName == "ShowBob"
	})
	if bobShowBroadcast.PlayerUpdate.TableAction.Seat != 1 {
		t.Fatalf("expected Bob ShowCards seat 1, got %d", bobShowBroadcast.PlayerUpdate.TableAction.Seat)
	}
	gotBobCards := bobShowBroadcast.PlayerUpdate.TableAction.Cards
	if len(gotBobCards) != 2 || gotBobCards[0] != bobHole1[0] || gotBobCards[1] != bobHole1[1] {
		t.Fatalf("expected authoritative Bob cards %v, got %v", bobHole1, gotBobCards)
	}

	_ = aliceWS.Close()
	_ = bobWS.Close()
	srv.Close()
}

func TestFoldWinOptionalShowCards(t *testing.T) {
	_, srv := newTestGateway(t)

	aliceCookie := loginTestUser(t, srv, "FoldAlice")
	bobCookie := loginTestUser(t, srv, "FoldBob")

	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"FoldShowRoom","big_blind":20,"starting_chips":2000,"time_to_bet_seconds":0}`))
	createReq.AddCookie(aliceCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=FoldShowRoom"
	dial := func(cookie *http.Cookie) *websocket.Conn {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c
	}

	waitFor := func(ws *websocket.Conn, desc string, pred func(ServerToPlayer) bool) ServerToPlayer {
		deadline := time.Now().Add(5 * time.Second)
		for {
			_ = ws.SetReadDeadline(deadline)
			var msg ServerToPlayer
			if err := ws.ReadJSON(&msg); err != nil {
				t.Fatalf("timed out waiting for %s: %v", desc, err)
			}
			if pred(msg) {
				return msg
			}
		}
	}

	aliceWS := dial(aliceCookie)
	bobWS := dial(bobCookie)

	_ = aliceWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 0}})
	_ = bobWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Sit, Seat: 1}})
	time.Sleep(80 * time.Millisecond)

	_ = aliceWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.Start}})

	aliceNH := waitFor(aliceWS, "Alice NewHand", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.NewHandUpdateT
	})
	bobNH := waitFor(bobWS, "Bob NewHand", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.NewHandUpdateT
	})

	betUpd := waitFor(aliceWS, "BetUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.BetUpdateT
	})

	var folderWS, winnerWS *websocket.Conn
	var winnerName string
	var winnerSeat int
	var winnerHole []poker.Card
	if betUpd.PlayerUpdate.CurrentBetter == "FoldAlice" {
		folderWS = aliceWS
		winnerWS = bobWS
		winnerName = "FoldBob"
		winnerSeat = 1
		winnerHole = bobNH.PlayerUpdate.Hole
	} else {
		folderWS = bobWS
		winnerWS = aliceWS
		winnerName = "FoldAlice"
		winnerSeat = 0
		winnerHole = aliceNH.PlayerUpdate.Hole
	}

	// Folder folds -> winner wins without showing by default.
	_ = folderWS.WriteJSON(PlayerRequest{Type: RoundActionT, RoundAction: model.RoundAction{ActionType: model.Fold}})

	ho := waitFor(folderWS, "HandOverUpdateT", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil && m.PlayerUpdate.Type == tableserver.HandOverUpdateT
	})
	if len(ho.PlayerUpdate.Winners) != 1 || len(ho.PlayerUpdate.Winners[0].Player.Hole) != 0 {
		t.Fatalf("expected fold winner's hole cards hidden by default, got %+v", ho.PlayerUpdate.Winners)
	}

	// Winner optionally clicks ShowCards during the post-hand show window.
	_ = winnerWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.ShowCards}})
	showBroadcast := waitFor(folderWS, "fold winner ShowCards broadcast", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.ShowCards &&
			m.PlayerUpdate.TableAction.PlayerName == winnerName
	})
	if showBroadcast.PlayerUpdate.TableAction.Seat != winnerSeat {
		t.Fatalf("expected seat %d, got %d", winnerSeat, showBroadcast.PlayerUpdate.TableAction.Seat)
	}
	gotCards := showBroadcast.PlayerUpdate.TableAction.Cards
	if len(gotCards) != 2 || gotCards[0] != winnerHole[0] || gotCards[1] != winnerHole[1] {
		t.Fatalf("expected winner hole %v, got %v", winnerHole, gotCards)
	}

	// Duplicate ShowCards by the same winner in the same show window must be rejected.
	_ = winnerWS.WriteJSON(PlayerRequest{Type: TableActionT, TableAction: tableserver.TableAction{TableActionType: tableserver.ShowCards}})
	dupResp := waitFor(winnerWS, "duplicate ShowCards error", func(m ServerToPlayer) bool {
		return m.Type == TableActionResponseT && m.TableActionResponse.TableAction.TableActionType == tableserver.ShowCards && m.TableActionResponse.Err != ""
	})
	if dupResp.TableActionResponse.Err == "" {
		t.Fatal("expected error on duplicate ShowCards")
	}

	_ = aliceWS.Close()
	_ = bobWS.Close()
	srv.Close()
}

func TestBlindScheduleCreateAndHostUpdate(t *testing.T) {
	_, srv := newTestGateway(t)

	hostCookie := loginTestUser(t, srv, "SchedHost")
	guestCookie := loginTestUser(t, srv, "SchedGuest")

	createReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/poker/tables",
		strings.NewReader(`{"name":"BlindSchedRoom","big_blind":20,"starting_chips":2000,"blind_increase_minutes":10}`))
	createReq.AddCookie(hostCookie)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", createResp.StatusCode)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/poker/ws?table=BlindSchedRoom"
	dial := func(cookie *http.Cookie) (*websocket.Conn, ServerToPlayer) {
		hdr := http.Header{}
		hdr.Add("Cookie", cookie.Name+"="+cookie.Value)
		hdr.Set("Origin", srv.URL)
		c, _, err := websocket.DefaultDialer.Dial(wsURL, hdr)
		if err != nil {
			t.Fatalf("WS dial failed: %v", err)
		}
		t.Cleanup(func() { _ = c.Close() })
		var initMsg ServerToPlayer
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if err := c.ReadJSON(&initMsg); err != nil {
			t.Fatalf("initial FullUpdate read failed: %v", err)
		}
		return c, initMsg
	}

	waitFor := func(ws *websocket.Conn, desc string, pred func(ServerToPlayer) bool) ServerToPlayer {
		deadline := time.Now().Add(4 * time.Second)
		for {
			_ = ws.SetReadDeadline(deadline)
			var msg ServerToPlayer
			if err := ws.ReadJSON(&msg); err != nil {
				t.Fatalf("timed out waiting for %s: %v", desc, err)
			}
			if pred(msg) {
				return msg
			}
		}
	}

	hostWS, initHost := dial(hostCookie)
	if initHost.PlayerUpdate.Table.TableConfig.BlindIncreaseInterval != 10*time.Minute {
		t.Fatalf("expected 10m BlindIncreaseInterval in FullUpdate, got %v",
			initHost.PlayerUpdate.Table.TableConfig.BlindIncreaseInterval)
	}
	guestWS, _ := dial(guestCookie)

	// Non-host cannot update blind schedule.
	_ = guestWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.UpdateBlindSchedule, Amount: 5},
	})
	nonHostErr := waitFor(guestWS, "non-host UpdateBlindSchedule error", func(m ServerToPlayer) bool {
		return m.Type == TableActionResponseT && m.TableActionResponse.TableAction.TableActionType == tableserver.UpdateBlindSchedule
	})
	if nonHostErr.TableActionResponse.Err == "" {
		t.Fatal("expected error when non-host attempts UpdateBlindSchedule")
	}

	// Host updates blind schedule to 15 minutes -> guest receives broadcast.
	_ = hostWS.WriteJSON(PlayerRequest{
		Type:        TableActionT,
		TableAction: tableserver.TableAction{TableActionType: tableserver.UpdateBlindSchedule, Amount: 15},
	})
	schedUpd := waitFor(guestWS, "UpdateBlindSchedule=15 broadcast", func(m ServerToPlayer) bool {
		return m.Type == PlayerUpdateT && m.PlayerUpdate != nil &&
			m.PlayerUpdate.Type == tableserver.TableUpdateT &&
			m.PlayerUpdate.TableAction.TableActionType == tableserver.UpdateBlindSchedule
	})
	if schedUpd.PlayerUpdate.TableAction.Amount != 15 {
		t.Fatalf("expected Amount=15, got %d", schedUpd.PlayerUpdate.TableAction.Amount)
	}

	_ = hostWS.Close()
	_ = guestWS.Close()
	srv.Close()
}


