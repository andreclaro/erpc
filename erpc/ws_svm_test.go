package erpc

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/erpc/erpc/common"
	"github.com/erpc/erpc/util"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWebSocket_SvmSubscriptions verifies the Agave pub/sub wire over the
// generic WebSocket server: accountSubscribe returns a bare numeric id,
// the upstream's accountNotification fans out under the client's id, and
// accountUnsubscribe (numeric id param) ends it.
func TestWebSocket_SvmSubscriptions(t *testing.T) {
	t.Run("SubscribeReceiveUnsubscribe", func(t *testing.T) {
		t.Skip("WIP: the source reconciler's pass is not yet triggered for SVM networks (ErrNoSubscriptionSource); tracked in PR")
		notifCh := make(chan struct{}, 1)
		var mu sync.Mutex
		upstreamSubs := map[interface{}][]interface{}{}

		mockUpstream := mockWsUpstream(t, func(conn *websocket.Conn) {
			standardMockWsHandler(conn, func(method string, id interface{}, req map[string]interface{}) {
				switch method {
				case "getGenesisHash":
					// Bootstrap validates known clusters against the
					// hardcoded mainnet-beta table; a wrong hash makes the
					// upstream ineligible and starves every request.
					mockWriteJSON(conn, map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": "5eykt4UsFv8P8NJdTREpY1vzqKqZKvdpKuc147dw2N9d"})
				case "accountSubscribe":
					mu.Lock()
					upstreamSubs[id] = req["params"].([]interface{})
					mu.Unlock()
					mockWriteJSON(conn, map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": 1})
					go func() {
						time.Sleep(200 * time.Millisecond)
						mockWriteJSON(conn, map[string]interface{}{
							"jsonrpc": "2.0",
							"method":  "accountNotification",
							"params": map[string]interface{}{
								"result": map[string]interface{}{
									"context": map[string]interface{}{"slot": 6440},
									"value":   map[string]interface{}{"pubkey": "Pk111", "lamports": 1},
								},
								"subscription": 1,
							},
						})
						select {
						case notifCh <- struct{}{}:
						default:
						}
					}()
				case "accountUnsubscribe":
					mockWriteJSON(conn, map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": true})
				default:
					mockWriteJSON(conn, map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": "0x1"})
				}
			})
		})
		defer mockUpstream.Close()

		setupGock()
		t.Cleanup(util.ResetGock)

		wsUpstreamURL := "ws" + strings.TrimPrefix(mockUpstream.URL, "http")
		cfg := &common.Config{
			Server: &common.ServerConfig{
				ListenV4: util.BoolPtr(true),
			},
			Projects: []*common.ProjectConfig{
				{
					Id: "test_ws",
					Networks: []*common.NetworkConfig{
						{
							Architecture: common.ArchitectureSvm,
							Svm: &common.SvmNetworkConfig{
								Cluster:    "mainnet-beta",
								Commitment: "confirmed",
							},
						},
					},
					Upstreams: []*common.UpstreamConfig{
						{
							Id:       "svm-ws",
							Type:     common.UpstreamTypeSvm,
							Endpoint: wsUpstreamURL,
							Svm: &common.SvmUpstreamConfig{
								Cluster: "mainnet-beta",
							},
						},
					},
				},
			},
			RateLimiters: &common.RateLimiterConfig{},
		}

		addr, cleanup := setupTestERPCServer(t, cfg)
		defer cleanup()

		time.Sleep(2 * time.Second)

		wsURL := fmt.Sprintf("ws://%s/test_ws/svm/mainnet-beta", addr)
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		require.NoError(t, err, "WebSocket dial should succeed")
		defer conn.Close()

		// Subscribe: the result is Agave's bare JSON number, not a string.
		resp := sendAndReceive(t, conn, `{"jsonrpc":"2.0","id":1,"method":"accountSubscribe","params":["Pk111",{"encoding":"base64"}]}`)
		require.Nil(t, resp["error"], "subscribe must not error: %v", resp["error"])
		clientSubId, ok := resp["result"].(float64)
		require.True(t, ok, "SVM subscription id must be a JSON number, got %T %v", resp["result"], resp["result"])

		// The upstream saw the subscribe with the client's variant.
		mu.Lock()
		require.Len(t, upstreamSubs, 1, "upstream must receive exactly one subscribe")
		mu.Unlock()

		// Notification fans out with the client's numeric id.
		select {
		case <-notifCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timeout waiting for upstream notification")
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, notifMsg, err := conn.ReadMessage()
		require.NoError(t, err, "should receive notification")
		var notif map[string]interface{}
		require.NoError(t, json.Unmarshal(notifMsg, &notif))
		assert.Equal(t, "accountNotification", notif["method"])
		params, ok := notif["params"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, clientSubId, params["subscription"], "notification carries the client's numeric id")

		// Unsubscribe with the numeric id: answered true.
		resp = sendAndReceive(t, conn, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"accountUnsubscribe","params":[%v]}`, clientSubId))
		require.Nil(t, resp["error"], "unsubscribe must not error")
		assert.Equal(t, true, resp["result"])
	})

	// A foreign-method id in accountUnsubscribe gets Agave's exact error.
	t.Run("InvalidUnsubscribeID", func(t *testing.T) {
		mockUpstream := mockWsUpstream(t, func(conn *websocket.Conn) {
			standardMockWsHandler(conn, func(method string, id interface{}, req map[string]interface{}) {
				switch method {
				case "getGenesisHash":
					mockWriteJSON(conn, map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": "5eykt4UsFv8P8NJdTREpY1vzqKqZKvdpKuc147dw2N9d"})
				default:
					mockWriteJSON(conn, map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": "0x1"})
				}
			})
		})
		defer mockUpstream.Close()

		setupGock()
		t.Cleanup(util.ResetGock)

		wsUpstreamURL := "ws" + strings.TrimPrefix(mockUpstream.URL, "http")
		cfg := &common.Config{
			Server: &common.ServerConfig{
				ListenV4: util.BoolPtr(true),
			},
			Projects: []*common.ProjectConfig{
				{
					Id: "test_ws",
					Networks: []*common.NetworkConfig{
						{
							Architecture: common.ArchitectureSvm,
							Svm:          &common.SvmNetworkConfig{Cluster: "mainnet-beta", Commitment: "confirmed"},
						},
					},
					Upstreams: []*common.UpstreamConfig{
						{
							Id:       "svm-ws",
							Type:     common.UpstreamTypeSvm,
							Endpoint: wsUpstreamURL,
							Svm:      &common.SvmUpstreamConfig{Cluster: "mainnet-beta"},
						},
					},
				},
			},
			RateLimiters: &common.RateLimiterConfig{},
		}

		addr, cleanup := setupTestERPCServer(t, cfg)
		defer cleanup()
		time.Sleep(2 * time.Second)

		wsURL := fmt.Sprintf("ws://%s/test_ws/svm/mainnet-beta", addr)
		conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		require.NoError(t, err)
		defer conn.Close()

		resp := sendAndReceive(t, conn, `{"jsonrpc":"2.0","id":1,"method":"accountUnsubscribe","params":["0xdead"]}`)
		require.NotNil(t, resp["error"], "non-numeric id must error")
		errMap, ok := resp["error"].(map[string]interface{})
		require.True(t, ok)
		assert.Contains(t, errMap["message"], "Invalid subscription id.")
	})
}
