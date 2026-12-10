package ddns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type groupDNSFixture struct {
	mu      sync.Mutex
	records []GroupRecord
	methods []string
	next    int
	fail    bool
}

func (f *groupDNSFixture) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if f.fail {
		w.WriteHeader(500)
		fmt.Fprint(w, `{"success":false,"errors":[{"message":"fixture-token"}]}`)
		return
	}
	if r.Method == "GET" {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		start := (page - 1) * 100
		if start > len(f.records) {
			start = len(f.records)
		}
		end := min(start+100, len(f.records))
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": f.records[start:end]})
		return
	}
	f.methods = append(f.methods, r.Method+" "+r.URL.Path)
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	var body map[string]any
	if r.Body != nil && r.Method != "DELETE" {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	switch r.Method {
	case "POST":
		f.next++
		rec := GroupRecord{ID: fmt.Sprintf("%032x", f.next+100), Name: body["name"].(string), Type: body["type"].(string), Content: body["content"].(string), TTL: int(body["ttl"].(float64))}
		f.records = append(f.records, rec)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "result": rec})
	case "PATCH":
		if len(body) != 1 || body["content"] == nil {
			http.Error(w, "unexpected patch", 400)
			return
		}
		for i := range f.records {
			if f.records[i].ID == id {
				f.records[i].Content = body["content"].(string)
				fmt.Fprint(w, `{"success":true,"result":{}}`)
				return
			}
		}
		http.Error(w, "missing record", 404)
	case "DELETE":
		for i := range f.records {
			if f.records[i].ID == id {
				f.records = append(f.records[:i], f.records[i+1:]...)
				fmt.Fprint(w, `{"success":true,"result":{}}`)
				return
			}
		}
		http.Error(w, "missing record", 404)
	default:
		http.Error(w, "unexpected method", 405)
	}
}

func groupFixture(t *testing.T, records []GroupRecord) (*groupDNSFixture, *Client, Config, string) {
	t.Helper()
	f := &groupDNSFixture{records: append([]GroupRecord(nil), records...)}
	s := httptest.NewTLSServer(http.HandlerFunc(f.handler))
	t.Cleanup(s.Close)
	cfg := DefaultConfig()
	cfg.RecordName = "group.example.com"
	cfg.Token = "fixture-token"
	return f, &Client{APIBase: s.URL, API: s.Client()}, cfg, strings.Repeat("a", 32)
}

func TestGroupDDNSPreservesOtherRecordsAndHandlesSharedIPs(t *testing.T) {
	id1, id2 := strings.Repeat("1", 32), strings.Repeat("2", 32)
	rec := func(id, ip string) GroupRecord {
		return GroupRecord{ID: id, Name: "group.example.com", Type: "A", Content: ip, TTL: 120}
	}
	for _, tc := range []struct {
		name                       string
		records                    []GroupRecord
		prev                       GroupBinding
		desired                    string
		protectedIDs, protectedIPs map[string]bool
		wantMethod                 string
		wantOld, wantOther         bool
	}{
		{"change one", []GroupRecord{rec(id1, "203.0.113.1"), rec(id2, "203.0.113.2")}, GroupBinding{id1, "203.0.113.1"}, "203.0.113.3", nil, nil, "PATCH", false, true},
		{"shared old IP", []GroupRecord{rec(id1, "203.0.113.1"), rec(id2, "203.0.113.2")}, GroupBinding{id1, "203.0.113.1"}, "203.0.113.3", map[string]bool{id1: true}, map[string]bool{"203.0.113.1": true}, "POST", true, true},
		{"merge into existing IP", []GroupRecord{rec(id1, "203.0.113.1"), rec(id2, "203.0.113.2")}, GroupBinding{id1, "203.0.113.1"}, "203.0.113.2", nil, nil, "DELETE", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, cfg, zone := groupFixture(t, tc.records)
			ctx := context.Background()
			list, err := c.GroupRecords(ctx, cfg, zone, "A")
			if err != nil {
				t.Fatal(err)
			}
			got, _, changed, err := c.SyncGroupMember(ctx, cfg, zone, "A", tc.desired, tc.prev, list, tc.protectedIDs, tc.protectedIPs)
			if err != nil || !changed || got.Address != tc.desired {
				t.Fatalf("result=%+v changed=%v err=%v", got, changed, err)
			}
			if len(f.methods) != 1 || !strings.HasPrefix(f.methods[0], tc.wantMethod+" ") {
				t.Fatalf("writes %v", f.methods)
			}
			hasOld, hasOther := false, false
			for _, r := range f.records {
				if r.Content == "203.0.113.1" {
					hasOld = true
				}
				if r.ID == id2 && r.Content == "203.0.113.2" && r.TTL == 120 {
					hasOther = true
				}
			}
			if hasOld != tc.wantOld || hasOther != tc.wantOther {
				t.Fatalf("other records changed: %+v", f.records)
			}
		})
	}
}

func TestGroupDDNSRefusesExternalChangesAndRetriesSafely(t *testing.T) {
	id := strings.Repeat("1", 32)
	rec := GroupRecord{ID: id, Name: "group.example.com", Type: "A", Content: "203.0.113.9", TTL: 120}
	f, c, cfg, zone := groupFixture(t, []GroupRecord{rec})
	list, err := c.GroupRecords(context.Background(), cfg, zone, "A")
	if err != nil {
		t.Fatal(err)
	}
	old := GroupBinding{id, "203.0.113.1"}
	got, _, _, err := c.SyncGroupMember(context.Background(), cfg, zone, "A", "203.0.113.3", old, list, nil, nil)
	if err == nil || got != old || len(f.methods) != 0 {
		t.Fatal("external edit was overwritten")
	}
	// A previous PATCH may have succeeded before the response was lost.
	got, _, changed, err := c.SyncGroupMember(context.Background(), cfg, zone, "A", "203.0.113.9", old, list, nil, nil)
	if err != nil || changed || got.Address != "203.0.113.9" || len(f.methods) != 0 {
		t.Fatal("failed to recover completed update")
	}
	f.fail = true
	_, err = c.GroupRecords(context.Background(), cfg, zone, "A")
	if err == nil || strings.Contains(err.Error(), cfg.Token) {
		t.Fatal("API error leaked credentials")
	}
}

func TestGroupDDNSPaginationAndFirstBinding(t *testing.T) {
	records := make([]GroupRecord, 101)
	for i := range records {
		records[i] = GroupRecord{ID: fmt.Sprintf("%032x", i+1), Name: "group.example.com", Type: "A", Content: fmt.Sprintf("203.0.113.%d", i+1)}
	}
	f, c, cfg, zone := groupFixture(t, records)
	list, err := c.GroupRecords(context.Background(), cfg, zone, "A")
	if err != nil || len(list) != 101 {
		t.Fatalf("pagination: %d %v", len(list), err)
	}
	got, after, changed, err := c.SyncGroupMember(context.Background(), cfg, zone, "A", "203.0.113.101", GroupBinding{}, list, nil, nil)
	if err != nil || changed || got.RecordID != records[100].ID || !reflect.DeepEqual(list, after) || len(f.methods) != 0 {
		t.Fatal("existing record on later page was not safely bound")
	}
}
