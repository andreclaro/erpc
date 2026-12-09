package svmpubsub

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/erpc/erpc/common"
)

func TestMethodsCoverAgaveSubscriptions(t *testing.T) {
	d := Default()
	if len(d.Methods()) != 18 {
		t.Fatalf("expected 18 methods, got %d", len(d.Methods()))
	}
	for _, m := range []string{
		"accountSubscribe", "accountUnsubscribe",
		"blockSubscribe", "blockUnsubscribe",
		"logsSubscribe", "logsUnsubscribe",
		"programSubscribe", "programUnsubscribe",
		"signatureSubscribe", "signatureUnsubscribe",
		"slotSubscribe", "slotUnsubscribe",
		"slotsUpdatesSubscribe", "slotsUpdatesUnsubscribe",
		"voteSubscribe", "voteUnsubscribe",
		"rootSubscribe", "rootUnsubscribe",
	} {
		if !d.IsSubscribe(strings.Replace(m, "Unsubscribe", "Subscribe", 1)) && !d.IsUnsubscribe(m) {
			t.Errorf("method %s not classified", m)
		}
	}
	if !d.IsSubscribe("accountSubscribe") || d.IsSubscribe("accountUnsubscribe") {
		t.Error("subscribe classification wrong")
	}
	if !d.IsUnsubscribe("accountUnsubscribe") || d.IsUnsubscribe("accountSubscribe") {
		t.Error("unsubscribe classification wrong")
	}
	if d.IsSubscribe("eth_subscribe") || d.IsSubscribe("subscribe") {
		t.Error("foreign methods must not classify")
	}
}

func TestSubscribeKindIsMethodWord(t *testing.T) {
	d := Default()
	kind, variant := d.SubscribeKind("programSubscribe", []interface{}{"9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb8yKdf4gB", map[string]interface{}{"encoding": "base64"}})
	if kind != "program" {
		t.Fatalf("kind = %q", kind)
	}
	if len(variant) != 2 {
		t.Fatalf("variant not passed through: %v", variant)
	}
}

func TestKindsRelayWithNotificationNames(t *testing.T) {
	d := Default()
	for kind, notif := range map[string]string{
		"account": "accountNotification", "block": "blockNotification",
		"logs": "logsNotification", "program": "programNotification",
		"signature": "signatureNotification", "slot": "slotNotification",
		"slotsUpdates": "slotsUpdatesNotification", "vote": "voteNotification",
		"root": "rootNotification",
	} {
		spec, ok := d.Kind(kind)
		if !ok || spec.Notification != notif {
			t.Errorf("kind %s: ok=%v notification=%q", kind, ok, spec.Notification)
		}
		if spec.Relay == nil {
			t.Errorf("kind %s: expected a relay spec", kind)
		}
	}
	if _, ok := d.Kind("receipts"); ok {
		t.Error("unknown kind must not resolve")
	}
	k, ok := d.NotificationKind("logsNotification")
	if !ok || k != "logs" {
		t.Errorf("NotificationKind(logsNotification) = %q, %v", k, ok)
	}
	if _, ok := d.NotificationKind("eth_subscription"); ok {
		t.Error("foreign notification must not resolve")
	}
}

func TestSubIDsAreAgaveNumbers(t *testing.T) {
	d := Default()
	a, err := d.NewSubID()
	if err != nil || a == "" {
		t.Fatalf("NewSubID = %q, %v", a, err)
	}
	b, _ := d.NewSubID()
	if ai, bi := json.Number(a), json.Number(b); ai.String() == bi.String() {
		t.Fatal("ids must increase")
	}
	enc := d.EncodeSubID(a)
	if string(enc) != a {
		t.Fatalf("EncodeSubID(%q) = %s, want bare JSON number", a, enc)
	}
	if strings.HasPrefix(string(enc), "\"") {
		t.Fatal("SVM ids are JSON numbers, not strings")
	}
	got, ok := d.DecodeSubID([]byte(a))
	if !ok || got != a {
		t.Fatalf("DecodeSubID(%s) = %q, %v", a, got, ok)
	}
	if _, ok := d.DecodeSubID([]byte(`"0xabc"`)); ok {
		t.Fatal("string ids must not decode")
	}
}

func TestUnsubscribeID(t *testing.T) {
	d := Default()
	if id, err := d.UnsubscribeID([]interface{}{float64(7)}); err != nil || id != "7" {
		t.Fatalf("numeric id = %q, %v", id, err)
	}
	if _, err := d.UnsubscribeID([]interface{}{}); err == nil || !strings.Contains(err.Error(), "Invalid subscription id.") {
		t.Fatalf("missing id err = %v", err)
	}
	if _, err := d.UnsubscribeID([]interface{}{float64(-1)}); err == nil {
		t.Fatal("negative id must error")
	}
	if _, err := d.UnsubscribeID([]interface{}{float64(1.5)}); err == nil {
		t.Fatal("fractional id must error")
	}
	if _, err := d.UnsubscribeID([]interface{}{"abc"}); err == nil {
		t.Fatal("non-numeric string id must error")
	}
}

func TestSubscribeRequestCommitmentInjection(t *testing.T) {
	d := Dialect{Commitment: "finalized"}
	m, params := d.SubscribeRequest("account", []interface{}{"Pubkey111", map[string]interface{}{"encoding": "base64"}})
	if m != "accountSubscribe" {
		t.Fatalf("method = %q", m)
	}
	opts, ok := params[1].(map[string]interface{})
	if !ok || opts["commitment"] != "finalized" || opts["encoding"] != "base64" {
		t.Fatalf("injected params = %v", params)
	}

	// Client-supplied commitment wins.
	_, params = d.SubscribeRequest("account", []interface{}{"Pk", map[string]interface{}{"commitment": "processed"}})
	if params[1].(map[string]interface{})["commitment"] != "processed" {
		t.Fatalf("client commitment overridden: %v", params)
	}

	// blockSubscribe clamps processed → confirmed (Agave rejects processed);
	// its config object is the second param, after the filter.
	_, params = d.SubscribeRequest("block", []interface{}{map[string]interface{}{"filter": "all"}})
	if c := params[1].(map[string]interface{})["commitment"]; c != "finalized" {
		t.Fatalf("block default commitment = %v", c)
	}
	_, params = d.SubscribeRequest("block", []interface{}{nil, map[string]interface{}{"commitment": "processed"}})
	if c := params[1].(map[string]interface{})["commitment"]; c != "confirmed" {
		t.Fatalf("block processed not clamped: %v", c)
	}

	// No-options kinds pass through untouched.
	m, params = d.SubscribeRequest("slot", nil)
	if m != "slotSubscribe" || params != nil {
		t.Fatalf("slot = %s %v", m, params)
	}
}

func TestSubscribeRequestWithoutDefaultPassesThrough(t *testing.T) {
	d := Default()
	_, params := d.SubscribeRequest("account", []interface{}{"Pk"})
	if len(params) != 1 {
		t.Fatalf("default dialect must not inject: %v", params)
	}
	// ...but blockSubscribe still clamps an explicit processed (config is
	// the second param).
	_, params = d.SubscribeRequest("block", []interface{}{nil, map[string]interface{}{"commitment": "processed"}})
	if c := params[1].(map[string]interface{})["commitment"]; c != "confirmed" {
		t.Fatalf("explicit processed not clamped without default: %v", c)
	}
}

func TestUnsubscribeRequestNumericID(t *testing.T) {
	d := Default()
	m, params := d.UnsubscribeRequest("account", "42")
	if m != "accountUnsubscribe" {
		t.Fatalf("method = %q", m)
	}
	if len(params) != 1 || params[0] != uint64(42) {
		t.Fatalf("params = %v, want numeric 42", params)
	}
}

func TestRelayKeys(t *testing.T) {
	accountNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"accountNotification","params":{"result":{"context":{"slot":6440},"value":{"pubkey":"9xQe","lamports":1}},"subscription":237}}`)
	if k := AccountKey(accountNotif); k != "9xQe:6440" {
		t.Fatalf("AccountKey = %q", k)
	}
	logsNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"logsNotification","params":{"result":{"context":{"slot":6441},"value":{"signature":"5ver","logs":["x"]}},"subscription":238}}`)
	if k := LogsKey(logsNotif); k != "5ver:6441" {
		t.Fatalf("LogsKey = %q", k)
	}
	blockNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"blockNotification","params":{"result":{"context":{"slot":6442},"value":{"block":{}}},"subscription":239}}`)
	if k := BlockKey(blockNotif); k != "6442" {
		t.Fatalf("BlockKey = %q", k)
	}
	rootNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"rootNotification","params":{"result":6443,"subscription":240}}`)
	if k := RootKey(rootNotif); k != "6443" {
		t.Fatalf("RootKey = %q", k)
	}
	slotNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"slotNotification","params":{"result":{"slot":6444,"parent":6443},"subscription":241}}`)
	if k := SlotKey(slotNotif); k != "6444" {
		t.Fatalf("SlotKey = %q", k)
	}
	slotsUpdatesNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"slotsUpdatesNotification","params":{"result":{"slot":6445,"type":"firstShredReceived"},"subscription":242}}`)
	if k := SlotsUpdatesKey(slotsUpdatesNotif); k != "6445:firstShredReceived" {
		t.Fatalf("SlotsUpdatesKey = %q", k)
	}
	voteNotif := json.RawMessage(`{"jsonrpc":"2.0","method":"voteNotification","params":{"result":[{"hash":"vH1","slots":[1]}],"subscription":243}}`)
	if k := VoteKey(voteNotif); k != "vH1" {
		t.Fatalf("VoteKey = %q", k)
	}
	if k := SignatureKey(json.RawMessage(`anything`)); k != "" {
		t.Fatalf("SignatureKey = %q, want pass-through", k)
	}
	if k := AccountKey(json.RawMessage(`not json`)); k != "" {
		t.Fatalf("garbage AccountKey = %q", k)
	}
}

func TestDialectImplementsInterface(t *testing.T) {
	var _ common.PubSubDialect = Dialect{}
}
