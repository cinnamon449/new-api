package controller

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/system_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// InterAPI's reset emails link to the customer portal (FORK_MAINTENANCE.md,
// "Customer password-reset links").

func TestPasswordResetLinkUsesCustomerFrontendAndEncodesParameters(t *testing.T) {
	t.Setenv("PASSWORD_RESET_BASE_URL", "https://interapi.example.com/")

	assert.Equal(
		t,
		"https://interapi.example.com/user/reset?email=operator%2Balerts%40example.com&token=token%2Fwith%3Fsymbols",
		passwordResetLink("operator+alerts@example.com", "token/with?symbols"),
	)
}

func TestPasswordResetLinkFallsBackToServerAddress(t *testing.T) {
	previousAddress := system_setting.ServerAddress
	system_setting.ServerAddress = "https://admin.example.com/"
	t.Cleanup(func() { system_setting.ServerAddress = previousAddress })
	t.Setenv("PASSWORD_RESET_BASE_URL", "")

	assert.Equal(
		t,
		"https://admin.example.com/user/reset?email=operator%40example.com&token=reset-token",
		passwordResetLink("operator@example.com", "reset-token"),
	)
}

// The helper alone proves nothing if a merge drops its call from
// SendPasswordResetEmail, so this test reads the email the handler sends.
func TestPasswordResetEmailLinksToThePortal(t *testing.T) {
	db := setupManageUserTestDB(t)
	user := model.User{
		Username: "reset-link-user", Password: "password", Email: "reset+link@example.com",
		Role: common.RoleCommonUser, Status: common.UserStatusEnabled, AffCode: "reset-link-aff",
	}
	require.NoError(t, db.Create(&user).Error)
	previousAddress := system_setting.ServerAddress
	system_setting.ServerAddress = "https://api.example.com"
	t.Cleanup(func() { system_setting.ServerAddress = previousAddress })
	t.Setenv("PASSWORD_RESET_BASE_URL", "https://portal.example.com")
	emails := captureSMTPMessages(t)

	recorder := httptest.NewRecorder()
	context, _ := gin.CreateTestContext(recorder)
	context.Request = httptest.NewRequest(http.MethodGet, "/api/reset_password?email="+url.QueryEscape(user.Email), nil)
	SendPasswordResetEmail(context)

	require.Equal(t, http.StatusOK, recorder.Code)
	select {
	case email := <-emails:
		assert.Contains(t, email, "https://portal.example.com/user/reset?email=reset%2Blink%40example.com&token=")
		assert.NotContains(t, email, "https://api.example.com/user/reset")
	case <-time.After(5 * time.Second):
		t.Fatal("the reset email was not sent")
	}
}

// captureSMTPMessages points the gateway's SMTP settings at a local server
// that accepts every message without authentication or TLS and delivers its
// data to the returned channel.
func captureSMTPMessages(t *testing.T) <-chan string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	host, portText, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)

	previousServer, previousPort, previousFrom := common.SMTPServer, common.SMTPPort, common.SMTPFrom
	previousAccount, previousToken := common.SMTPAccount, common.SMTPToken
	previousSSL, previousStartTLS := common.SMTPSSLEnabled, common.SMTPStartTLSEnabled
	common.SMTPServer, common.SMTPPort, common.SMTPFrom = host, port, "noreply@example.com"
	common.SMTPAccount, common.SMTPToken = "", ""
	common.SMTPSSLEnabled, common.SMTPStartTLSEnabled = false, false
	t.Cleanup(func() {
		common.SMTPServer, common.SMTPPort, common.SMTPFrom = previousServer, previousPort, previousFrom
		common.SMTPAccount, common.SMTPToken = previousAccount, previousToken
		common.SMTPSSLEnabled, common.SMTPStartTLSEnabled = previousSSL, previousStartTLS
	})

	messages := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		session := textproto.NewConn(conn)
		_ = session.PrintfLine("220 localhost")
		for {
			line, err := session.ReadLine()
			if err != nil {
				return
			}
			verb, _, _ := strings.Cut(strings.ToUpper(line), " ")
			switch verb {
			case "DATA":
				_ = session.PrintfLine("354 send the message")
				data, err := session.ReadDotBytes()
				if err != nil {
					return
				}
				messages <- string(data)
				_ = session.PrintfLine("250 queued")
			case "QUIT":
				_ = session.PrintfLine("221 bye")
				return
			default:
				_ = session.PrintfLine("250 ok")
			}
		}
	}()
	return messages
}
