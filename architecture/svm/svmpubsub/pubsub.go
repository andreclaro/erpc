// Package svmpubsub is the SVM WebSocket subscription dialect: Agave's
// per-kind subscribe/unsubscribe methods ("accountSubscribe", ...),
// incrementing u64 subscription ids, and "<kind>Notification" envelopes.
// A leaf package, so clients can use it without importing architecture/svm.
//
// Solana's pub/sub wire is documented at
// https://solana.com/developers/docs/rpc/websocket. The dialect is
// Agave-faithful on the wire: subscription ids are JSON numbers (not
// strings), notifications name their kind ("logsNotification"), and
// blockSubscribe rejects "processed" commitment (Agave does).
package svmpubsub

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/erpc/erpc/common"
	"github.com/erpc/erpc/util"
)

// Method names, one "<kind>Subscribe"/"<kind>Unsubscribe" pair per kind, as
// Agave's websocket-jsonrpc-server registers them.
const (
	MethodAccountSubscribe        = "accountSubscribe"
	MethodAccountUnsubscribe      = "accountUnsubscribe"
	MethodBlockSubscribe          = "blockSubscribe"
	MethodBlockUnsubscribe        = "blockUnsubscribe"
	MethodLogsSubscribe           = "logsSubscribe"
	MethodLogsUnsubscribe         = "logsUnsubscribe"
	MethodProgramSubscribe        = "programSubscribe"
	MethodProgramUnsubscribe      = "programUnsubscribe"
	MethodSignatureSubscribe      = "signatureSubscribe"
	MethodSignatureUnsubscribe    = "signatureUnsubscribe"
	MethodSlotSubscribe           = "slotSubscribe"
	MethodSlotUnsubscribe         = "slotUnsubscribe"
	MethodSlotsUpdatesSubscribe   = "slotsUpdatesSubscribe"
	MethodSlotsUpdatesUnsubscribe = "slotsUpdatesUnsubscribe"
	MethodVoteSubscribe           = "voteSubscribe"
	MethodVoteUnsubscribe         = "voteUnsubscribe"
	MethodRootSubscribe           = "rootSubscribe"
	MethodRootUnsubscribe         = "rootUnsubscribe"

	MethodNotificationSuffix = "Notification"
)

// Subscription kinds: the method's kind word, what the relay feed topics
// and the chain-served dispatch key on.
const (
	KindAccount      = "account"
	KindBlock        = "block"
	KindLogs         = "logs"
	KindProgram      = "program"
	KindSignature    = "signature"
	KindSlot         = "slot"
	KindSlotsUpdates = "slotsUpdates"
	KindVote         = "vote"
	KindRoot         = "root"
)

// Relay bounds (spec §12, §15.2 style). SVM streams are slot-cadenced and
// mostly unbounded address spaces, so variant caps sit higher than EVM's
// 16-ring pending-tx feed; keys stay 32 B and the per-network key ceiling
// bounds dedup memory like every other relayed kind.
const (
	AccountRingSize         = 10_000
	AccountMaxKeys          = 100_000
	AccountMaxVariants      = 1_024
	BlockRingSize           = 100
	BlockMaxKeys            = 10_000
	BlockMaxVariants        = 64
	LogsRingSize            = 10_000
	LogsMaxKeys             = 100_000
	LogsMaxVariants         = 1_024
	ProgramRingSize         = 10_000
	ProgramMaxKeys          = 100_000
	ProgramMaxVariants      = 1_024
	SignatureRingSize       = 10
	SignatureMaxKeys        = 100_000
	SignatureMaxVariants    = 1_024
	SlotRingSize            = 1_000
	SlotMaxKeys             = 10_000
	SlotMaxVariants         = 1
	SlotsUpdatesRingSize    = 1_000
	SlotsUpdatesMaxKeys     = 100_000
	SlotsUpdatesMaxVariants = 1
	VoteRingSize            = 1_000
	VoteMaxKeys             = 100_000
	VoteMaxVariants         = 1
	RootRingSize            = 1_000
	RootMaxKeys             = 10_000
	RootMaxVariants         = 1

	DedupFor  = 60 * time.Second
	SilentMax = 30 * time.Minute
)

// SilentAfter is a quiet relay topic's grace before the feed re-asks its
// sources; a var so tests can shorten it.
var SilentAfter = util.NewDuration(60 * time.Second)

var (
	accountRelay = &common.RelaySpec{
		RingSize: AccountRingSize, DedupFor: DedupFor,
		MaxKeys: AccountMaxKeys, MaxVariants: AccountMaxVariants,
		Key: AccountKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	blockRelay = &common.RelaySpec{
		RingSize: BlockRingSize, DedupFor: DedupFor,
		MaxKeys: BlockMaxKeys, MaxVariants: BlockMaxVariants,
		Key: BlockKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	logsRelay = &common.RelaySpec{
		RingSize: LogsRingSize, DedupFor: DedupFor,
		MaxKeys: LogsMaxKeys, MaxVariants: LogsMaxVariants,
		Key: LogsKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	programRelay = &common.RelaySpec{
		RingSize: ProgramRingSize, DedupFor: DedupFor,
		MaxKeys: ProgramMaxKeys, MaxVariants: ProgramMaxVariants,
		Key: ProgramKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	signatureRelay = &common.RelaySpec{
		RingSize: SignatureRingSize, DedupFor: DedupFor,
		MaxKeys: SignatureMaxKeys, MaxVariants: SignatureMaxVariants,
		Key: SignatureKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	slotRelay = &common.RelaySpec{
		RingSize: SlotRingSize, DedupFor: DedupFor,
		MaxKeys: SlotMaxKeys, MaxVariants: SlotMaxVariants,
		Key: SlotKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	slotsUpdatesRelay = &common.RelaySpec{
		RingSize: SlotsUpdatesRingSize, DedupFor: DedupFor,
		MaxKeys: SlotsUpdatesMaxKeys, MaxVariants: SlotsUpdatesMaxVariants,
		Key: SlotsUpdatesKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	voteRelay = &common.RelaySpec{
		RingSize: VoteRingSize, DedupFor: DedupFor,
		MaxKeys: VoteMaxKeys, MaxVariants: VoteMaxVariants,
		Key: VoteKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
	rootRelay = &common.RelaySpec{
		RingSize: RootRingSize, DedupFor: DedupFor,
		MaxKeys: RootMaxKeys, MaxVariants: RootMaxVariants,
		Key: RootKey, SilentAfter: SilentAfter, SilentMax: SilentMax,
		Placement: common.PlacementAll,
	}
)

var methods = []string{
	MethodAccountSubscribe, MethodAccountUnsubscribe,
	MethodBlockSubscribe, MethodBlockUnsubscribe,
	MethodLogsSubscribe, MethodLogsUnsubscribe,
	MethodProgramSubscribe, MethodProgramUnsubscribe,
	MethodSignatureSubscribe, MethodSignatureUnsubscribe,
	MethodSlotSubscribe, MethodSlotUnsubscribe,
	MethodSlotsUpdatesSubscribe, MethodSlotsUpdatesUnsubscribe,
	MethodVoteSubscribe, MethodVoteUnsubscribe,
	MethodRootSubscribe, MethodRootUnsubscribe,
}

// Dialect is the SVM common.PubSubDialect. The zero value is the plain
// wire dialect: client params pass through untouched and subscription ids
// start at 1. Commitment, when set, is the network default the upstream
// subscribe request is injected with when the client did not name one —
// clamped per kind the way Agave clamps (blockSubscribe never accepts
// "processed").
type Dialect struct {
	Commitment string
}

// Default is the config-free dialect: Agave wire, no commitment injection.
func Default() Dialect { return Dialect{} }

var _ common.PubSubDialect = Dialect{}

// subIDCounter issues Agave-faithful incrementing u64 ids, per process the
// way Agave's is per node; ids only need uniqueness within one connection,
// and eRPC's relay keys topics by variant, not id.
var subIDCounter atomic.Uint64

func (d Dialect) Methods() []string { return methods }

func (d Dialect) IsSubscribe(method string) bool {
	return strings.HasSuffix(method, "Subscribe") && !strings.HasSuffix(method, "Unsubscribe") && isKindMethod(method)
}

func (d Dialect) IsUnsubscribe(method string) bool {
	return strings.HasSuffix(method, "Unsubscribe") && isKindMethod(method)
}

// isKindMethod reports method names one of the nine known kinds spells.
func isKindMethod(method string) bool {
	kind := method
	kind = strings.TrimSuffix(kind, "Subscribe")
	kind = strings.TrimSuffix(kind, "Unsubscribe")
	_, ok := kindSpec(kind)
	return ok
}

// SubscribeKind is the method's kind word; the rest of the params name the
// variant.
func (d Dialect) SubscribeKind(method string, params []interface{}) (string, []interface{}) {
	kind := strings.TrimSuffix(method, "Subscribe")
	return kind, params
}

func (d Dialect) Kind(kind string) (common.KindSpec, bool) {
	spec, ok := kindSpec(kind)
	if !ok {
		return common.KindSpec{}, false
	}
	return common.KindSpec{
		Notification: kind + MethodNotificationSuffix,
		Relay:        spec,
	}, true
}

func kindSpec(kind string) (*common.RelaySpec, bool) {
	switch kind {
	case KindAccount:
		return accountRelay, true
	case KindBlock:
		return blockRelay, true
	case KindLogs:
		return logsRelay, true
	case KindProgram:
		return programRelay, true
	case KindSignature:
		return signatureRelay, true
	case KindSlot:
		return slotRelay, true
	case KindSlotsUpdates:
		return slotsUpdatesRelay, true
	case KindVote:
		return voteRelay, true
	case KindRoot:
		return rootRelay, true
	}
	return nil, false
}

// NewSubID is the next u64 as a string key; Agave numbers subscriptions
// 1, 2, 3, ... and eRPC keeps the same wire numbers on client connections.
func (d Dialect) NewSubID() (string, error) {
	return strconv.FormatUint(subIDCounter.Add(1), 10), nil
}

// EncodeSubID renders the id as the bare JSON number Agave clients parse.
func (d Dialect) EncodeSubID(id string) json.RawMessage {
	return json.RawMessage(id)
}

// DecodeSubID accepts the JSON number an SVM node names a subscription by.
func (d Dialect) DecodeSubID(raw []byte) (string, bool) {
	var n uint64
	if err := common.SonicCfg.Unmarshal(raw, &n); err != nil {
		return "", false
	}
	return strconv.FormatUint(n, 10), true
}

// UnsubscribeID reads params[0] as the numeric id; Agave's error on a bad
// id is "Invalid subscription id." — kept verbatim so clients that match
// on it keep working.
func (d Dialect) UnsubscribeID(params []interface{}) (string, error) {
	if len(params) == 0 {
		return "", errInvalidSubscriptionID("")
	}
	switch v := params[0].(type) {
	case float64:
		if v < 0 || v != float64(uint64(v)) {
			return "", errInvalidSubscriptionID(fmt.Sprintf("%v", params[0]))
		}
		return strconv.FormatUint(uint64(v), 10), nil
	case string:
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			return strconv.FormatUint(n, 10), nil
		}
		return "", errInvalidSubscriptionID(v)
	default:
		return "", errInvalidSubscriptionID(fmt.Sprintf("%v", params[0]))
	}
}

// errInvalidSubscriptionID is Agave's exact answer to a bad unsubscribe id:
// invalid-params (-32602) with the verbatim message. A raw
// ErrJsonRpcExceptionInternal, because TranslateToJsonRpcException rewrites
// every typed error's message — including ErrSubscriptionNotFound's — and
// this one passes through untouched.
func errInvalidSubscriptionID(id string) error {
	return common.NewErrJsonRpcExceptionInternal(
		0,
		common.JsonRpcErrorInvalidArgument,
		"Invalid subscription id.",
		common.NewErrSubscriptionNotFound(id),
		nil,
	)
}

// SubscribeRequest is "<kind>Subscribe" with the variant's params,
// commitment-injected when the dialect carries a network default and the
// client did not name one. blockSubscribe's commitment is clamped
// processed → confirmed: Agave rejects "processed" there outright.
func (d Dialect) SubscribeRequest(kind string, variant []interface{}) (string, []interface{}) {
	return kind + "Subscribe", d.withCommitment(kind, variant)
}

// UnsubscribeRequest is "<kind>Unsubscribe" naming the numeric id.
func (d Dialect) UnsubscribeRequest(kind, id string) (string, []interface{}) {
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		// Unreachable for ids this dialect issued; keep the wire numeric.
		return kind + "Unsubscribe", []interface{}{id}
	}
	return kind + "Unsubscribe", []interface{}{n}
}

// NotificationKind is the method's kind word: "logsNotification" is the
// "logs" kind's envelope.
func (d Dialect) NotificationKind(method string) (string, bool) {
	if !strings.HasSuffix(method, MethodNotificationSuffix) {
		return "", false
	}
	kind := strings.TrimSuffix(method, MethodNotificationSuffix)
	_, ok := kindSpec(kind)
	return kind, ok
}

// commitmentOptionsIndex is where the variant's options object sits per
// kind: none for the no-param kinds. blockSubscribe's config object is
// its second param, after the filter.
var commitmentOptionsIndex = map[string]int{
	KindAccount:   1,
	KindBlock:     1,
	KindLogs:      1,
	KindProgram:   1,
	KindSignature: 1,
}

// withCommitment injects the dialect's default commitment into the kind's
// options object when the client named none, creating the object when the
// kind takes one, and clamps what lands for blockSubscribe. When there is
// nothing to inject the variant passes through untouched.
func (d Dialect) withCommitment(kind string, variant []interface{}) []interface{} {
	idx, hasOptions := commitmentOptionsIndex[kind]
	def := strings.ToLower(d.Commitment)
	if def != "finalized" && def != "confirmed" && def != "processed" {
		def = ""
	}
	if !hasOptions {
		return variant
	}
	findOpts := func() (map[string]interface{}, bool) {
		if len(variant) > idx {
			if m, ok := variant[idx].(map[string]interface{}); ok {
				return m, true
			}
		}
		return nil, false
	}
	if opts, ok := findOpts(); ok {
		if c, s := opts["commitment"].(string); s && c != "" {
			if kind == KindBlock && strings.ToLower(c) == "processed" {
				opts["commitment"] = "confirmed"
			}
			return variant
		}
	}
	if def == "" {
		return variant
	}
	out := make([]interface{}, len(variant))
	copy(out, variant)
	for len(out) <= idx {
		out = append(out, nil)
	}
	opts, _ := out[idx].(map[string]interface{})
	if opts == nil {
		opts = map[string]interface{}{}
		out[idx] = opts
	}
	if kind == KindBlock && def == "processed" {
		def = "confirmed"
	}
	opts["commitment"] = def
	return out
}

// Key functions: an SVM stream's identity in the relay's dedup set.
// Notifications carry a context slot; repeats of one update across
// upstreams share pubkey (or signature) and slot, so that pair is the key.

// AccountKey is "<pubkey>:<slot>".
func AccountKey(raw json.RawMessage) string {
	return keyWithSlot(raw, func(v interface{}) string {
		if m, ok := v.(map[string]interface{}); ok {
			if pk, ok := m["pubkey"].(string); ok {
				return pk
			}
		}
		return ""
	})
}

// ProgramKey is "<pubkey>:<slot>" of the account that matched.
func ProgramKey(raw json.RawMessage) string { return AccountKey(raw) }

// LogsKey is "<signature>:<slot>": one transaction's logs per slot.
func LogsKey(raw json.RawMessage) string {
	return keyWithSlot(raw, func(v interface{}) string {
		if m, ok := v.(map[string]interface{}); ok {
			if sig, ok := m["signature"].(string); ok {
				return sig
			}
		}
		return ""
	})
}

// SignatureKey is the subscribed signature's terminal notification: the
// payload is the err string and does not repeat the signature, so there is
// no stable identity to dedup on and the relay passes every terminal
// notification through.
func SignatureKey(raw json.RawMessage) string { return "" }

// BlockKey is the block's slot.
func BlockKey(raw json.RawMessage) string {
	var env struct {
		Params struct {
			Result struct {
				Context struct {
					Slot uint64 `json:"slot"`
				} `json:"context"`
			} `json:"result"`
		} `json:"params"`
	}
	if err := common.SonicCfg.Unmarshal(raw, &env); err != nil {
		return ""
	}
	return strconv.FormatUint(env.Params.Result.Context.Slot, 10)
}

// SlotKey is the notification's slot; the kind runs one variant.
func SlotKey(raw json.RawMessage) string {
	var env struct {
		Params struct {
			Result struct {
				Slot uint64 `json:"slot"`
			} `json:"result"`
		} `json:"params"`
	}
	if err := common.SonicCfg.Unmarshal(raw, &env); err != nil {
		return ""
	}
	return strconv.FormatUint(env.Params.Result.Slot, 10)
}

// SlotsUpdatesKey is "<slot>:<type>" — first-shred-by-slot shares a slot
// with completed banks.
func SlotsUpdatesKey(raw json.RawMessage) string {
	var env struct {
		Params struct {
			Result struct {
				Slot uint64 `json:"slot"`
				Type string `json:"type"`
			} `json:"result"`
		} `json:"params"`
	}
	if err := common.SonicCfg.Unmarshal(raw, &env); err != nil {
		return ""
	}
	return strconv.FormatUint(env.Params.Result.Slot, 10) + ":" + env.Params.Result.Type
}

// VoteKey is the vote's hash.
func VoteKey(raw json.RawMessage) string {
	var env struct {
		Params struct {
			Result []struct {
				Hash string `json:"hash"`
			} `json:"result"`
		} `json:"params"`
	}
	if err := common.SonicCfg.Unmarshal(raw, &env); err != nil || len(env.Params.Result) == 0 {
		return ""
	}
	return env.Params.Result[0].Hash
}

// RootKey is the rooted slot.
func RootKey(raw json.RawMessage) string {
	var env struct {
		Params struct {
			Result uint64 `json:"result"`
		} `json:"params"`
	}
	if err := common.SonicCfg.Unmarshal(raw, &env); err != nil {
		return ""
	}
	return strconv.FormatUint(env.Params.Result, 10)
}

// keyWithSlot joins the identity fn's value with the notification's
// context slot; "" when the notification carries neither. The context
// rides inside result, as Agave's notification envelopes put it there.
func keyWithSlot(raw json.RawMessage, identity func(interface{}) string) string {
	var env struct {
		Params struct {
			Result struct {
				Context struct {
					Slot uint64 `json:"slot"`
				} `json:"context"`
				Value interface{} `json:"value"`
			} `json:"result"`
		} `json:"params"`
	}
	if err := common.SonicCfg.Unmarshal(raw, &env); err != nil {
		return ""
	}
	id := identity(env.Params.Result.Value)
	if id == "" {
		return ""
	}
	return id + ":" + strconv.FormatUint(env.Params.Result.Context.Slot, 10)
}
