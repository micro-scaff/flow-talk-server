package routers_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"flow-talk/models"
	"flow-talk/routers"

	"github.com/gin-gonic/gin"
	mySqlDriver "github.com/go-sql-driver/mysql"
	"github.com/gorilla/websocket"
)

func TestReleaseRoutesRejectDemoAndMissingCredentials(t *testing.T) {
	engine := gin.New()
	routers.InitRouter(engine, models.AppConfig{HTTP: models.HTTPConfig{Mode: gin.ReleaseMode}, DemoAuthEnabled: true})
	for _, check := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, "/api/auth/external", `{"provider":"demo","access_token":"local-test"}`, http.StatusForbidden},
		{http.MethodPost, "/api/ws/ticket", "", http.StatusUnauthorized},
		{http.MethodGet, "/api/ws", "", http.StatusUnauthorized},
		{http.MethodGet, "/api/conversations", "", http.StatusUnauthorized},
	} {
		request := httptest.NewRequest(check.method, check.path, strings.NewReader(check.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		if response.Code != check.status {
			t.Fatalf("%s %s: got %d, want %d", check.method, check.path, response.Code, check.status)
		}
	}
}

func TestHTTPAndWebSocketWithMySQL(t *testing.T) {
	dsn := os.Getenv("FLOW_TALK_TEST_DSN")
	if dsn == "" {
		t.Skip("set FLOW_TALK_TEST_DSN for the HTTP and WebSocket integration test")
	}
	parsed, err := mySqlDriver.ParseDSN(dsn)
	if err != nil || !strings.HasPrefix(parsed.DBName, "flow_talk_test") {
		t.Fatal("test DSN must select a database named flow_talk_test*")
	}
	if err := models.InitDB(models.MySQLConfig{DSN: dsn}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = models.CloseDB() })
	t.Setenv("FLOW_TALK_MEDIA_DIR", t.TempDir())

	cfg := models.AppConfig{
		HTTP: models.HTTPConfig{Mode: gin.ReleaseMode},
		JWT:  models.JWTConfig{Secret: strings.Repeat("fixture-", 5), TTL: time.Hour},
	}
	// 配置临时 Redis 时，发送和接收分属不同 Gin 进程视图，验证订阅广播而非本机内存广播。
	if redisAddress := os.Getenv("FLOW_TALK_TEST_REDIS_ADDR"); redisAddress != "" {
		suffix := fmt.Sprintf("flow-test:%d", time.Now().UnixNano())
		cfg.Redis = models.RedisConfig{Enabled: true, Addr: redisAddress, Channel: suffix, KeyPrefix: suffix, PresenceTTL: 2 * time.Minute}
		if err := models.InitRedis(cfg.Redis); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = models.CloseRedis() })
	}
	makeServer := func() *httptest.Server {
		engine := gin.New()
		routers.InitRouter(engine, cfg)
		server := httptest.NewServer(engine)
		t.Cleanup(server.Close)
		return server
	}
	sender, recipient := makeServer(), (*httptest.Server)(nil)
	if cfg.Redis.Enabled {
		t.Log("Redis integration uses separate sender and recipient routers")
		recipient = makeServer()
	} else {
		recipient = sender
	}

	call := func(server *httptest.Server, method, path, token string, body any, want int, result any) http.Header {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequest(method, server.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != want {
			detail, _ := io.ReadAll(response.Body)
			t.Fatalf("%s: got %d, want %d (%s)", path, response.StatusCode, want, detail)
		}
		if result != nil {
			var responseBody struct{ Data json.RawMessage }
			if err := json.NewDecoder(response.Body).Decode(&responseBody); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(responseBody.Data, result); err != nil {
				t.Fatal(err)
			}
		}
		return response.Header
	}
	type loginResponse struct {
		Token string
		User  models.UserDTO
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var alice, bob loginResponse
	const bmpAvatar = "data:image/bmp;base64,Qk06AAAAAAAAADYAAAAoAAAAAQAAAAEAAAABABgAAAAAAAQAAAAAAAAAAAAAAAAAAAAAAAAAAID/AA=="
	aliceCredentials := map[string]string{"username": "alice" + suffix, "password": "fixture-password"}
	registerHeaders := call(sender, http.MethodPost, "/api/auth/register", "", map[string]string{
		"username": aliceCredentials["username"], "password": aliceCredentials["password"], "avatar_base64": bmpAvatar,
	}, 200, &alice)
	call(recipient, http.MethodPost, "/api/auth/register", "", map[string]string{"username": "bob" + suffix, "password": "fixture-password"}, 200, &bob)
	wantAvatar := fmt.Sprintf("/api/static/user-avatars/%d", alice.User.ID)
	if alice.User.AvatarURL != wantAvatar || bob.User.AvatarURL != "" {
		t.Fatal("registration must return a proxy URL only for users with avatars")
	}
	var loggedIn loginResponse
	call(sender, http.MethodPost, "/api/auth/login", "", aliceCredentials, 200, &loggedIn)
	var me models.UserDTO
	call(sender, http.MethodGet, "/api/me", loggedIn.Token, nil, 200, &me)
	if loggedIn.User.AvatarURL != wantAvatar || me.AvatarURL != wantAvatar {
		t.Fatal("login and current user must return the same proxy URL as registration")
	}
	avatarRequest, err := http.NewRequest(http.MethodGet, sender.URL+wantAvatar, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range (&http.Response{Header: registerHeaders}).Cookies() {
		avatarRequest.AddCookie(cookie)
	}
	avatarResponse, err := sender.Client().Do(avatarRequest)
	if err != nil {
		t.Fatal(err)
	}
	avatarBytes, err := io.ReadAll(avatarResponse.Body)
	_ = avatarResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if avatarResponse.StatusCode != http.StatusOK || avatarResponse.Header.Get("Content-Type") != "image/bmp" || !bytes.HasPrefix(avatarBytes, []byte("BM")) {
		t.Fatalf("avatar proxy: got status %d and type %q, want BMP with status 200", avatarResponse.StatusCode, avatarResponse.Header.Get("Content-Type"))
	}

	var conversation models.ConversationDetailDTO
	call(sender, http.MethodPost, "/api/conversations/direct", alice.Token, map[string]int64{"target_user_id": bob.User.ID}, 200, &conversation)

	connect := func(server *httptest.Server, loginToken string, origin string) *websocket.Conn {
		t.Helper()
		var ticket struct{ Ticket string }
		call(server, http.MethodPost, "/api/ws/ticket", loginToken, nil, 200, &ticket)
		// 握手票据只能用于 WebSocket，不能替代 REST API 的会话凭据。
		call(server, http.MethodPost, "/api/ws/ticket", ticket.Ticket, nil, 401, nil)
		address := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/ws?ticket=" + url.QueryEscape(ticket.Ticket)
		connection, response, err := websocket.DefaultDialer.Dial(address, http.Header{"Origin": {origin}})
		if err != nil {
			if response != nil {
				_ = response.Body.Close()
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		if err := connection.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		return connection
	}
	bobSocket := connect(recipient, bob.Token, recipient.URL)
	aliceSocket := connect(sender, alice.Token, sender.URL)

	if err := aliceSocket.WriteJSON(map[string]any{
		"type": "message.send", "request_id": "fixture-request",
		"payload": map[string]any{"conversation_id": conversation.ID, "client_msg_id": suffix, "message_type": "text", "content": map[string]string{"text": "integration message"}},
	}); err != nil {
		t.Fatal(err)
	}

	readMessage := func(socket *websocket.Conn, eventType string) models.MessageDTO {
		t.Helper()
		for {
			var event models.WSEvent
			if err := socket.ReadJSON(&event); err != nil {
				t.Fatal(err)
			}
			if event.Type == eventType {
				var message models.MessageDTO
				if err := json.Unmarshal(event.Payload, &message); err != nil {
					t.Fatal(err)
				}
				return message
			}
		}
	}
	acked := readMessage(aliceSocket, models.WSEventMessageAck)
	delivered := readMessage(bobSocket, models.WSEventMessageDeliver)
	if acked.ID != delivered.ID || acked.ID <= 0 {
		t.Fatalf("ack and delivery disagree: %d != %d", acked.ID, delivered.ID)
	}
}
