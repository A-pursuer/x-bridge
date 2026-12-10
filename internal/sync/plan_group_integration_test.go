package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xboard-bridge/xboard-xui-bridge/internal/config"
	"github.com/xboard-bridge/xboard-xui-bridge/internal/protocol"
	"github.com/xboard-bridge/xboard-xui-bridge/internal/store"
	"github.com/xboard-bridge/xboard-xui-bridge/internal/xboard"
	"github.com/xboard-bridge/xboard-xui-bridge/internal/xui"
)

func TestPlanGroupAgainstMySQL(t *testing.T) {
	root := os.Getenv("PLAN_GROUP_TEST_URL")
	if root == "" {
		t.Skip("requires the isolated XBoard MySQL fixture")
	}
	var f struct {
		Admin                    string `json:"admin_token"`
		Plan, Old, Target, Empty int
		Nodes                    []int
	}
	content, err := os.ReadFile(os.Getenv("PLAN_GROUP_TEST_FIXTURE"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &f); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "bridge.db")
	st, err := store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	adapter, _ := protocol.For(config.ProtocolVLESS)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	removed := make([]int, 3)
	clients := make([]map[string]xui.ClientSettings, 3)
	blockDelete := true
	var workers []*bridgeWorker
	for i, node := range f.Nodes {
		clients[i] = map[string]xui.ClientSettings{}
		panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out := func(obj any) { _ = json.NewEncoder(w).Encode(map[string]any{"success": true, "obj": obj}) }
			switch {
			case r.URL.Path == "/panel/api/inbounds/get/1":
				list := make([]xui.ClientSettings, 0, len(clients[i]))
				for _, c := range clients[i] {
					list = append(list, c)
				}
				out(map[string]any{"id": 1, "settings": map[string]any{"clients": list}})
			case r.URL.Path == "/panel/api/inbounds/list":
				traffic := make([]map[string]any, 0, len(clients[i]))
				for _, c := range clients[i] {
					traffic = append(traffic, map[string]any{"email": c.Email, "up": 700, "down": 300})
				}
				out([]any{map[string]any{"id": 1, "clientStats": traffic}})
			case r.URL.Path == "/panel/api/clients/bulkCreate":
				var adds []struct {
					Client xui.ClientSettings `json:"client"`
				}
				_ = json.NewDecoder(r.Body).Decode(&adds)
				for _, a := range adds {
					clients[i][a.Client.Email] = a.Client
				}
				out(map[string]any{"created": len(adds)})
			case strings.HasPrefix(r.URL.Path, "/panel/api/clients/update/"):
				var c xui.ClientSettings
				_ = json.NewDecoder(r.Body).Decode(&c)
				clients[i][c.Email] = c
				out(true)
			case strings.HasPrefix(r.URL.Path, "/panel/api/clients/del/"):
				if i != 0 || !blockDelete {
					delete(clients[i], strings.TrimPrefix(r.URL.Path, "/panel/api/clients/del/"))
					removed[i]++
				}
				out(true)
			default:
				t.Errorf("unexpected panel request %s", r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer panel.Close()
		xc, err := xui.New(config.Xui{APIHost: panel.URL, APIToken: "fixture", TimeoutSec: 5}, log)
		if err != nil {
			t.Fatal(err)
		}
		workers = append(workers, &bridgeWorker{
			cfg:     config.Bridge{Name: string(rune('a' + i)), XuiInboundID: 1, XboardNodeID: node, XboardNodeType: "vless"},
			adapter: adapter, store: st, log: log, xuiC: xc, xboardC: xboard.New(config.Xboard{APIHost: root, Token: "group-test-node", TimeoutSec: 5}),
		})
	}
	sync := func(i int) {
		t.Helper()
		if err := workers[i].syncUsers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for i := range workers {
		sync(i)
	}
	if len(clients[0]) != 1 || len(clients[1]) != 0 || len(clients[2]) != 1 {
		t.Fatal("initial access differs")
	}

	call := func(method, path string, body map[string]any, status int) map[string]any {
		t.Helper()
		var b io.Reader
		if body != nil {
			data, _ := json.Marshal(body)
			b = bytes.NewReader(data)
		}
		req, _ := http.NewRequest(method, root+"/api/v2/group-test-admin/plan/group-move/"+path, b)
		req.Header.Set("Authorization", "Bearer "+f.Admin)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/json")
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			body, _ := io.ReadAll(res.Body)
			t.Fatalf("status %d want %d: %s", res.StatusCode, status, body)
		}
		var envelope struct{ Data map[string]any }
		_ = json.NewDecoder(res.Body).Decode(&envelope)
		return envelope.Data
	}
	want := map[string]any{"plan_id": f.Plan, "expected_group_id": f.Old, "group_id": f.Target, "operation_key": "1c3213f1-79af-4c19-bf4a-055dc55dc336"}
	if m := call("POST", "start", want, 200); m["phase"] != "draining" {
		t.Fatal(m)
	}
	if m := call("POST", "start", want, 200); m["phase"] != "draining" {
		t.Fatal(m)
	}
	sync(0)
	for _, c := range clients[0] {
		if c.Enable {
			t.Fatal("old client still enabled")
		}
	}
	sync(1)
	sync(2)
	if len(clients[1]) != 0 || len(clients[2]) != 1 {
		t.Fatal("cutover precedes settlement or shared client dropped")
	}
	// Reopen the durable bridge state after disabling, before the tail batch is submitted.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = store.OpenSQLite(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range workers {
		w.store = st
	}
	rows, err := st.ListRetirements(ctx, "a")
	if err != nil || len(rows) != 1 || rows[0].State != "disabled" {
		t.Fatalf("retirement not persisted: %v %v", rows, err)
	}
	rows[0].UpdatedAt = time.Now().Unix() - 30
	if err := st.SaveRetirement(ctx, rows[0]); err != nil {
		t.Fatal(err)
	}
	sync(0)
	sync(0)
	if err := workers[0].syncUsers(ctx); err == nil || !strings.Contains(err.Error(), "still reports retired client") {
		t.Fatalf("false deletion acknowledgement accepted: %v", err)
	}
	if m := call("POST", "start", want, 200); m["phase"] != "draining" {
		t.Fatal(m)
	}
	blockDelete = false
	sync(0)
	sync(1)
	sync(2)
	if m := call("POST", "start", want, 200); m["phase"] != "completed" {
		t.Fatal(m)
	}
	if removed[0] != 1 || removed[2] != 0 || len(clients[0]) != 0 || len(clients[1]) != 1 || len(clients[2]) != 1 {
		t.Fatal("final node memberships incorrect")
	}
}
