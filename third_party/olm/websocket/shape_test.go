package websocket

// Drivetek: tests for checkJSONShape and the read pump dropping a message
// that fails it.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// siteConfig mirrors peers.SiteConfig's wire fields (216 bytes, like the
// real one); peers imports this package, so the test can't use it.
type siteConfig struct {
	SiteId         int      `json:"siteId"`
	Name           string   `json:"name,omitempty"`
	Endpoint       string   `json:"endpoint,omitempty"`
	LocalEndpoints []string `json:"localEndpoints,omitempty"`
	RelayEndpoint  string   `json:"relayEndpoint,omitempty"`
	PublicKey      string   `json:"publicKey,omitempty"`
	ServerIP       string   `json:"serverIP,omitempty"`
	ServerPort     uint16   `json:"serverPort,omitempty"`
	RemoteSubnets  []string `json:"remoteSubnets,omitempty"`
	AllowedIps     []string `json:"allowedIps,omitempty"`
	Aliases        []struct {
		Alias        string `json:"alias"`
		AliasAddress string `json:"aliasAddress"`
	} `json:"aliases,omitempty"`
	ActiveLocalEndpoint string `json:"-"`
	RelayPort           uint16 `json:"-"`
}

// emptyObjectFlood is {"sites":[{},{},…]} of about size bytes.
func emptyObjectFlood(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"sites":[{}`)
	for b.Len() < size-3 {
		b.WriteString(`,{}`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

// bigOrg is a connect message for an org of n sites, each with three local
// endpoints, four remote subnets, its allowed IPs and ten aliases.
func bigOrg(n int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"tunnelIP":"100.90.128.5/18","utilitySubnet":"100.96.128.0/24","sites":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"siteId":%d,"name":"site-%d.branch.example.com","endpoint":"203.0.113.%d:51820",`+
			`"localEndpoints":["192.168.%d.10:51820","10.0.%d.10:51820","172.16.%d.10:51820"],`+
			`"relayEndpoint":"relay.example.com:21820","publicKey":"Rv1mZJ0B7mlpBo1kN0+4D5f6t1Qg7cmz9I1aJ3RZbnU=",`+
			`"serverIP":"100.89.%d.%d","serverPort":51820,`+
			`"remoteSubnets":["10.%d.0.0/16","192.168.%d.0/24","172.20.%d.0/24","fd00:%x::/64"],`+
			`"allowedIps":["100.89.%d.%d/32"],"aliases":[`,
			i, i, i%250, i%250, i%250, i%250, i/250, i%250, i%250, i%250, i%250, i, i/250, i%250)
		for a := range 10 {
			if a > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"alias":"service-%d.site-%d.internal","aliasAddress":"100.96.%d.%d"}`, a, i, i%250, a)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}`)
	return b.Bytes()
}

func TestCheckJSONShapeRejectsFloods(t *testing.T) {
	// The finding: a 32 MiB {} flood decoded to about 8 GiB.
	if err := checkJSONShape(emptyObjectFlood(32 << 20)); !errors.Is(err, errJSONShape) {
		t.Fatalf("32 MiB {} flood: err = %v, want errJSONShape", err)
	}
	// Under the 4 MiB cap of a batched olm/wg/peer/add.
	if err := checkJSONShape(emptyObjectFlood(4 << 20)); !errors.Is(err, errJSONShape) {
		t.Fatalf("4 MiB {} flood: err = %v, want errJSONShape", err)
	}

	// Many short arrays: no single one is too long, the total is.
	var b bytes.Buffer
	b.WriteString(`{"sites":[`)
	for i := range maxJSONArrayLen {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"aliases":[{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{},{}]}`)
	}
	b.WriteString(`]}`)
	if err := checkJSONShape(b.Bytes()); err == nil || !strings.Contains(err.Error(), "values") {
		t.Fatalf("many short arrays: err = %v, want the value cap", err)
	}

	deep := strings.Repeat("[", maxJSONDepth+1) + strings.Repeat("]", maxJSONDepth+1)
	if err := checkJSONShape([]byte(deep)); !errors.Is(err, errJSONShape) {
		t.Fatalf("deep nesting: err = %v, want errJSONShape", err)
	}
	ok := strings.Repeat("[", maxJSONDepth) + strings.Repeat("]", maxJSONDepth)
	if err := checkJSONShape([]byte(ok)); err != nil {
		t.Fatalf("nesting of exactly maxJSONDepth: %v", err)
	}
}

func TestCheckJSONShapeCounts(t *testing.T) {
	arr := func(n int) []byte {
		return []byte("[" + strings.TrimSuffix(strings.Repeat(`"a,]",`, n), ",") + "]")
	}
	if err := checkJSONShape(arr(maxJSONArrayLen)); err != nil {
		t.Errorf("array of exactly maxJSONArrayLen: %v", err)
	}
	if err := checkJSONShape(arr(maxJSONArrayLen + 1)); !errors.Is(err, errJSONShape) {
		t.Errorf("array over maxJSONArrayLen: err = %v", err)
	}
	// Keys, escapes, empty containers and strings holding brackets and
	// commas don't count as values.
	for _, s := range []string{
		`null`, `{}`, `[]`, `[[],{}]`, `{"a":[],"b":{}}`, `{"k\"[,":"v\\,]",  "n": [1, 2.5e3, true, false, null]}`,
	} {
		if err := checkJSONShape([]byte(s)); err != nil {
			t.Errorf("checkJSONShape(%s): %v", s, err)
		}
	}
	for _, s := range []string{`[`, `{"a":"`, `]`, `[}`, `{]`} {
		if err := checkJSONShape([]byte(s)); err == nil {
			t.Errorf("checkJSONShape(%s) accepted malformed input", s)
		}
	}
}

// A big real org passes with room to spare, and the largest message the
// caps allow decodes to a bounded size.
func TestCheckJSONShapeRealisticOrg(t *testing.T) {
	org := bigOrg(5000)
	if len(org) > maxFullSetDataSize {
		t.Fatalf("a 5,000-site org is %d bytes, over maxFullSetDataSize", len(org))
	}
	if err := checkJSONShape(org); err != nil {
		t.Fatalf("5,000-site org refused: %v", err)
	}
	t.Logf("5,000-site org: %d bytes", len(org))
	var v struct{ Sites []siteConfig }
	if err := json.Unmarshal(org, &v); err != nil || len(v.Sites) != 5000 {
		t.Fatalf("decode: %d sites, %v", len(v.Sites), err)
	}

	// The worst {} flood the caps allow: maxJSONArrayLen sites.
	flood := emptyObjectFlood(3*maxJSONArrayLen + 10)
	if err := checkJSONShape(flood); err != nil {
		t.Fatalf("flood at the cap refused: %v", err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	var f struct{ Sites []siteConfig }
	if err := json.Unmarshal(flood, &f); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	t.Logf("largest allowed {} flood (%d bytes) allocated %d bytes", len(flood), after.TotalAlloc-before.TotalAlloc)
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Fatalf("decoding the largest allowed flood allocated %d bytes", got)
	}
}

// The read pump drops a message that fails the shape check and still
// delivers the next one.
func TestReadPumpDropsOversizedShape(t *testing.T) {
	flood := append([]byte(`{"type":"olm/wg/peer/add","data":`), emptyObjectFlood(1<<20)...)
	flood = append(flood, '}')
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, flood)
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"olm/wg/peer/add","data":{"siteId":7}}`))
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan json.RawMessage, 2)
	c := &Client{
		handlers: map[string]MessageHandler{"olm/wg/peer/add": func(msg WSMessage) { got <- msg.Data }},
		done:     make(chan struct{}),
		pongWait: time.Minute,
	}
	pumpDone := make(chan struct{})
	go func() {
		c.readPumpWithDisconnectDetection(conn)
		close(pumpDone)
	}()
	select {
	case data := <-got:
		if string(data) != `{"siteId":7}` {
			t.Errorf("handler got %d bytes, want only the small message", len(data))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler not called")
	}
	close(c.done)
	conn.Close()
	<-pumpDone
}

// Drivetek: a connect or sync dropped by the limits is reported through
// onMessageRejected (so olm can put it in the status); other dropped
// messages are only logged.
func TestReadPumpReportsRejectedFullSet(t *testing.T) {
	wrap := func(typ string, data []byte) []byte {
		m := append([]byte(`{"type":"`+typ+`","data":`), data...)
		return append(m, '}')
	}
	flood := emptyObjectFlood(1 << 20)
	oversized := bytes.Repeat([]byte(" "), maxFullSetDataSize+1)
	oversized[0], oversized[len(oversized)-1] = '"', '"'
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, wrap("olm/wg/peer/add", flood))
		_ = conn.WriteMessage(websocket.TextMessage, wrap("olm/wg/connect", flood))
		_ = conn.WriteMessage(websocket.TextMessage, wrap("olm/sync", oversized))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"olm/wg/peer/add","data":{"siteId":7}}`))
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	type rejection struct{ typ, reason string }
	rejected := make(chan rejection, 4)
	delivered := make(chan struct{}, 1)
	c := &Client{
		handlers: map[string]MessageHandler{"olm/wg/peer/add": func(WSMessage) { delivered <- struct{}{} }},
		done:     make(chan struct{}),
		pongWait: time.Minute,
	}
	c.OnMessageRejected(func(typ, reason string) { rejected <- rejection{typ, reason} })
	pumpDone := make(chan struct{})
	go func() {
		c.readPumpWithDisconnectDetection(conn)
		close(pumpDone)
	}()
	select {
	case <-delivered:
	case <-time.After(10 * time.Second):
		t.Fatal("handler not called")
	}
	close(c.done)
	conn.Close()
	<-pumpDone
	close(rejected)

	var got []rejection
	for r := range rejected {
		got = append(got, r)
	}
	if len(got) != 2 || got[0].typ != "olm/wg/connect" || got[1].typ != "olm/sync" {
		t.Fatalf("rejections %+v, want connect then sync only", got)
	}
	if !strings.Contains(got[0].reason, "values") && !strings.Contains(got[0].reason, "elements") {
		t.Errorf("connect reason %q does not name the shape limit", got[0].reason)
	}
	if !strings.Contains(got[1].reason, "byte limit") {
		t.Errorf("sync reason %q does not name the size limit", got[1].reason)
	}
}
