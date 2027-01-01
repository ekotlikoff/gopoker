package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	model "github.com/ekotlikoff/gopoker/internal/model/table"
	tableserver "github.com/ekotlikoff/gopoker/internal/server/backend"
	"github.com/gorilla/websocket"
)

func newTestGateway(t *testing.T) (*Gateway, *httptest.Server) {
	t.Helper()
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
