package subscriptions

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fishman/clashpulse/config"
	"gopkg.in/yaml.v3"
)

func extract(t *testing.T, source string) (map[string]any, *Usage, int) {
	t.Helper()
	var document map[string]any
	if err := yaml.Unmarshal([]byte(source), &document); err != nil {
		t.Fatal(err)
	}
	usage, dropped := ExtractInfo(document)
	return document, usage, dropped
}

const infoProfile = `proxies:
  - name: "剩余流量：%s"
    type: direct
  - name: "套餐到期：%s"
    type: direct
  - name: real
    type: direct
proxy-groups:
  - name: g
    type: select
    proxies: ["剩余流量：%[1]s", "套餐到期：%[2]s", real]
`

func TestExtractInfoParsesSizes(t *testing.T) {
	for value, want := range map[string]int64{
		"512 MB":    512 << 20,
		"1.5GB":     3 << 29,
		"2 TB":      2 << 40,
		"881.94 GB": int64(math.Round(881.94 * (1 << 30))),
		"10 B":      10,
	} {
		_, usage, dropped := extract(t, fmt.Sprintf(infoProfile, value, "长期有效"))
		if usage == nil || usage.Total != want || dropped != 0 {
			t.Errorf("%q = %+v dropped %d, want %d", value, usage, dropped, want)
		}
	}
}

func TestExtractInfoDropsMalformedValue(t *testing.T) {
	document, usage, dropped := extract(t, fmt.Sprintf(infoProfile, "n/a", "soon"))
	if usage != nil || dropped != 2 {
		t.Fatalf("usage = %+v dropped %d", usage, dropped)
	}
	if got := len(document["proxies"].([]any)); got != 1 {
		t.Fatalf("malformed info line kept as a proxy: %d proxies", got)
	}
}

func TestExtractInfoExpiry(t *testing.T) {
	_, usage, _ := extract(t, fmt.Sprintf(infoProfile, "1 GB", "长期有效"))
	if usage == nil || usage.ExpiresAt != 0 {
		t.Fatalf("long-term = %+v", usage)
	}
	_, usage, _ = extract(t, fmt.Sprintf(infoProfile, "1 GB", "2030-01-02"))
	if want := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC).Unix(); usage == nil || usage.ExpiresAt != want {
		t.Fatalf("dated = %+v, want %d", usage, want)
	}
}

func TestExtractInfoRemovesItemsFromProxiesAndGroups(t *testing.T) {
	document, _, _ := extract(t, fmt.Sprintf(infoProfile, "1 GB", "长期有效"))
	proxies := document["proxies"].([]any)
	members := document["proxy-groups"].([]any)[0].(map[string]any)["proxies"].([]any)
	if len(proxies) != 1 || len(members) != 1 || members[0] != "real" {
		t.Fatalf("proxies %v members %v", proxies, members)
	}
}

func TestMergeInfoDerivesUsageFromTheRemainder(t *testing.T) {
	info := &Usage{Total: 30, ExpiresAt: 7} // 30 bytes remain
	// The header's volume stands; used is total minus remaining, and the
	// header's own used bytes yield to it.
	if got := mergeInfo(&Usage{Upload: 5, Download: 5, Total: 100, ExpiresAt: 9}, info); *got != (Usage{Upload: 5, Download: 65, Total: 100, ExpiresAt: 9}) {
		t.Fatalf("used not derived: %+v", got)
	}
	// A header with no used bytes still ends up with the true usage.
	if got := mergeInfo(&Usage{Total: 100}, info); *got != (Usage{Download: 70, Total: 100, ExpiresAt: 7}) {
		t.Fatalf("empty header usage: %+v", got)
	}
	// More remaining than the volume contradicts the header: ignored.
	if got := mergeInfo(&Usage{Upload: 9, Download: 9, Total: 20}, &Usage{Total: 50}); got.Upload != 9 || got.Download != 9 || got.Total != 20 {
		t.Fatalf("contradiction: %+v", got)
	}
	// No header total: the remainder plus the used bytes is the volume.
	if got := mergeInfo(&Usage{Upload: 5, Download: 5}, info); *got != (Usage{Upload: 5, Download: 5, Total: 40, ExpiresAt: 7}) {
		t.Fatalf("gaps not filled: %+v", got)
	}
	if got := mergeInfo(&Usage{Upload: 5, Download: 5, Total: 100}, nil); got.Total != 100 || got.Upload != 5 {
		t.Fatalf("no info line changed the header: %+v", got)
	}
	if got := mergeInfo(nil, info); *got != *info {
		t.Fatalf("info only: %+v", got)
	}
	if got := mergeInfo(nil, nil); got != nil {
		t.Fatalf("empty = %+v", got)
	}
}

func TestRefreshReadsUsageFromInfoItems(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, infoProfile, "1 GB", "长期有效")
	}))
	defer server.Close()
	_, service := makeService(t, server,
		func(_ context.Context, profile []byte) ([]byte, error) { return profile, nil },
		func(context.Context, []byte) error { return nil })
	if _, err := service.Add(config.Subscription{ID: "info", URL: server.URL, Enabled: true, AllowHTTP: true}); err != nil {
		t.Fatal(err)
	}
	result, err := service.Refresh(context.Background(), "info")
	if err != nil || result.Usage == nil || result.Usage.Total != 1<<30 {
		t.Fatalf("refresh = %+v, %v", result, err)
	}
	if strings.Contains(fmt.Sprint(service.List()), "剩余") {
		t.Fatal("info text leaked into entries")
	}
}

func TestRefreshHeaderWinsOverDisagreeingInfoItems(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Subscription-Userinfo", "upload=5; download=5; total=100; expire=1800000000")
		_, _ = fmt.Fprintf(w, infoProfile, "1 GB", "2030-01-02")
	}))
	defer server.Close()
	_, service := makeService(t, server,
		func(_ context.Context, profile []byte) ([]byte, error) { return profile, nil },
		func(context.Context, []byte) error { return nil })
	if _, err := service.Add(config.Subscription{ID: "both", URL: server.URL, Enabled: true, AllowHTTP: true}); err != nil {
		t.Fatal(err)
	}
	result, err := service.Refresh(context.Background(), "both")
	if want := (Usage{Upload: 5, Download: 5, Total: 100, ExpiresAt: 1800000000}); err != nil || result.Usage == nil || *result.Usage != want {
		t.Fatalf("usage = %+v, %v, want %+v", result.Usage, err, want)
	}
}

func TestUnchangedRefreshBackfillsUsageFromStoredInfoItems(t *testing.T) {
	notModified := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if notModified && r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprintf(w, infoProfile, "1 GB", "长期有效")
	}))
	defer server.Close()
	store, service := makeService(t, server,
		func(_ context.Context, profile []byte) ([]byte, error) { return profile, nil },
		func(context.Context, []byte) error { return nil })
	if _, err := service.Add(config.Subscription{ID: "old", URL: server.URL, Enabled: true, AllowHTTP: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Refresh(context.Background(), "old"); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock() // a snapshot stored before info items were read
	record := store.records["old"]
	record.Usage = nil
	store.records["old"] = record
	store.mu.Unlock()
	notModified = true
	result, err := service.Refresh(context.Background(), "old")
	if err != nil || result.Usage == nil || result.Usage.Total != 1<<30 {
		t.Fatalf("refresh = %+v, %v", result, err)
	}
	if entries := service.List(); len(entries) != 1 || entries[0].Usage == nil || entries[0].Usage.Total != 1<<30 {
		t.Fatalf("usage not stored: %+v", entries)
	}
}

func TestStripInfoRemovesMetadataEverywhere(t *testing.T) {
	profile := `proxies:
  - {name: "剩余流量：1 GB", type: direct}
  - {name: "套餐到期：2030-01-02", type: direct}
  - {name: "网址：https://example.com", type: direct}
  - {name: "电报：t.example", type: direct}
  - {name: "邮箱：a@example.com", type: direct}
  - {name: "节点少请下载新客户端", type: direct}
  - {name: "⬇️国内访问地址 example.net ➡️", type: direct}
  - {name: "https://example.org/x", type: direct}
  - {name: real, type: direct}
proxy-groups:
  - {name: g, type: select, proxies: ["网址：https://example.com", "https://example.org/x", "节点少请下载新客户端", real]}
`
	var document map[string]any
	if err := yaml.Unmarshal([]byte(profile), &document); err != nil {
		t.Fatal(err)
	}
	usage, _ := ExtractInfo(document)
	proxies := document["proxies"].([]any)
	members := document["proxy-groups"].([]any)[0].(map[string]any)["proxies"].([]any)
	if len(proxies) != 1 || len(members) != 1 || members[0] != "real" {
		t.Fatalf("proxies %v members %v", proxies, members)
	}
	if usage == nil || usage.Total != 1<<30 {
		t.Fatalf("usage = %+v", usage)
	}
}

// The remainder is kept in state: a not-modified refresh with fresh headers
// still derives used traffic from it, and both survive a restart.
func TestRemainderAndUsageSurviveUnchangedRefreshAndRestart(t *testing.T) {
	const total = int64(10) << 30
	notModified := false
	upload := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Subscription-Userinfo", fmt.Sprintf("upload=%d; download=0; total=%d", upload, total))
		if notModified && r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprintf(w, infoProfile, "1 GB", "长期有效")
	}))
	defer server.Close()
	store, service := makeService(t, server,
		func(_ context.Context, profile []byte) ([]byte, error) { return profile, nil },
		func(context.Context, []byte) error { return nil })
	if _, err := service.Add(config.Subscription{ID: "kept", URL: server.URL, Enabled: true, AllowHTTP: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Refresh(context.Background(), "kept"); err != nil {
		t.Fatal(err)
	}
	notModified, upload = true, 1<<20
	result, err := service.Refresh(context.Background(), "kept")
	if want := (Usage{Upload: 1 << 20, Download: 9<<30 - 1<<20, Total: total}); err != nil || result.Usage == nil || *result.Usage != want {
		t.Fatalf("304 usage = %+v, %v, want %+v", result.Usage, err, want)
	}
	reopened, err := NewStore(store.dir)
	if err != nil {
		t.Fatal(err)
	}
	record := reopened.records["kept"]
	if record.Usage == nil || *record.Usage != *result.Usage || record.Info == nil || record.Info.Total != 1<<30 {
		t.Fatalf("not persisted: usage %+v info %+v", record.Usage, record.Info)
	}
}
