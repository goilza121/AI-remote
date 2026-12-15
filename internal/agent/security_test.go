package agent_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/goilza121/AI-remote/internal/agent"
	"github.com/goilza121/AI-remote/internal/auth"
	"github.com/goilza121/AI-remote/internal/relay"
	"github.com/goilza121/AI-remote/internal/ui"
)

func TestSecurity_NonLoopbackBlockedAndBruteForceLockout(t *testing.T) {
	authMgr, err := auth.LoadOrCreate(t.TempDir(), "")
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	node := agent.NewNode(authMgr, 17099, 0, true)
	mux := http.NewServeMux()
	node.RegisterRoutes(mux)
	mux.Handle("/", node.ProtectLocalUI(ui.Handler()))

	// 1. Simulate a LAN attacker (192.168.1.88) trying to open the victim's Web UI or /api/status to steal the PIN
	reqUI := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUI.RemoteAddr = "192.168.1.88:54321"
	recUI := httptest.NewRecorder()
	mux.ServeHTTP(recUI, reqUI)
	if recUI.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for non-loopback UI request, got %d", recUI.Code)
	}

	reqAPI := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	reqAPI.RemoteAddr = "192.168.1.88:54322"
	recAPI := httptest.NewRecorder()
	mux.ServeHTTP(recAPI, reqAPI)
	if recAPI.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for non-loopback /api/status request, got %d", recAPI.Code)
	}

	// 2. Localhost (127.0.0.1) GET /api/status must succeed, while POST without CSRF cookie/header must be rejected (403)
	reqLocalGet := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	reqLocalGet.RemoteAddr = "127.0.0.1:54323"
	recLocalGet := httptest.NewRecorder()
	mux.ServeHTTP(recLocalGet, reqLocalGet)
	if recLocalGet.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for localhost /api/status, got %d", recLocalGet.Code)
	}

	reqCSRF := httptest.NewRequest(http.MethodPost, "/api/pin/rotate", strings.NewReader("{}"))
	reqCSRF.RemoteAddr = "127.0.0.1:54324"
	recCSRF := httptest.NewRecorder()
	mux.ServeHTTP(recCSRF, reqCSRF)
	if recCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for POST without CSRF token, got %d", recCSRF.Code)
	}

	// 3. Brute-force PIN lockout: 5 wrong attempts locks out the attacker IP, even if the 6th attempt has the right PIN!
	attackerIP := "10.0.0.77:60000"
	realPIN := authMgr.GetConfig().SessionPIN
	for i := 0; i < auth.MaxFailedPINAttempts; i++ {
		ok, _, _ := authMgr.VerifySecretWithRateLimit(attackerIP, "000000")
		if ok {
			t.Fatalf("unexpected success with wrong PIN")
		}
	}

	okAfterLock, _, rem := authMgr.VerifySecretWithRateLimit(attackerIP, realPIN)
	if okAfterLock || rem <= 0 {
		t.Fatalf("expected attacker IP to be locked out even with valid PIN (ok=%v, rem=%d)", okAfterLock, rem)
	}
}

func TestSecurity_GlobalBruteForceAndRelayTokenAuth(t *testing.T) {
	// 1. Distributed WAN ControllerID spray (10 different randomized ControllerIDs) must trigger host-wide global lockout
	authMgr, err := auth.LoadOrCreate(t.TempDir(), "")
	if err != nil {
		t.Fatalf("LoadOrCreate: %v", err)
	}
	if authMgr.GetConfig().Permissions.AllowTerminal {
		t.Fatalf("expected AllowTerminal to be disabled by default for new installs")
	}
	if !authMgr.GetConfig().AutoRotatePIN {
		t.Fatalf("expected AutoRotatePIN to be enabled by default for new installs")
	}

	realPIN := authMgr.GetConfig().SessionPIN
	for i := 0; i < auth.MaxGlobalFailedPINAttempts; i++ {
		spoofedID := "wan:99900000" + string(rune('0'+i%10)) + string(rune('a'+i))
		ok, _, _ := authMgr.VerifySecretWithRateLimit(spoofedID, "000000")
		if ok {
			t.Fatalf("unexpected success with wrong PIN")
		}
	}

	okAfterGlobal, _, rem := authMgr.VerifySecretWithRateLimit("wan:fresh-controller-id", realPIN)
	if okAfterGlobal || rem <= 0 {
		t.Fatalf("expected host-wide global lockout to block fresh WAN ControllerID (ok=%v, rem=%d)", okAfterGlobal, rem)
	}

	// 2. Relay Auth Token enforcement: missing/wrong token must return 401, valid ?auth= must return 200
	relaySrv := relay.NewServer()
	relaySrv.SetAuthToken("super-secret-relay-key")
	rMux := http.NewServeMux()
	relaySrv.RegisterRoutes(rMux)

	recUnauth := httptest.NewRecorder()
	rMux.ServeHTTP(recUnauth, httptest.NewRequest(http.MethodGet, "/relay/peers", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for /relay/peers without token, got %d", recUnauth.Code)
	}

	recAuth := httptest.NewRecorder()
	rMux.ServeHTTP(recAuth, httptest.NewRequest(http.MethodGet, "/relay/peers?auth=super-secret-relay-key", nil))
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /relay/peers with valid ?auth= token, got %d", recAuth.Code)
	}
}
