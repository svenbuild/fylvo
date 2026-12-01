package email

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
	"github.com/wneessen/go-mail"
)

func TestFailing(t *testing.T) {
	t.Cleanup(resetStatus)
	expect := func(err error, failed bool) {
		resetStatus()
		noteSent(err)
		require.Equal(t, failed, Failing(), "%v", err)
	}
	expect(nil, false)
	expect(errors.New("connection refused"), true)
	expect(&mail.SendError{Reason: mail.ErrConnCheck}, true)
	expect(fmt.Errorf("wrapped: %w", &mail.SendError{Reason: mail.ErrSMTPMailFrom}), true)
	expect(&mail.SendError{Reason: mail.ErrSMTPRcptTo}, false)
	noteSent(errors.New("connection refused"))
	noteSent(nil)
	require.False(t, Failing())
	require.True(t, Sent())
}

// A provider that refuses one message for what is in it.
func TestVerdictOnAMessage(t *testing.T) {
	t.Cleanup(resetStatus)
	failing := func(reason mail.SendErrReason) bool {
		noteSent(&mail.SendError{Reason: reason})
		return Failing()
	}
	resetStatus()
	for _, reason := range []mail.SendErrReason{mail.ErrSMTPDataClose, mail.ErrSMTPData} {
		require.False(t, failing(reason))
		require.False(t, failing(reason))
		noteSent(nil)
	}
	require.False(t, failing(mail.ErrSMTPDataClose))
	require.False(t, failing(mail.ErrSMTPDataClose))
	require.True(t, failing(mail.ErrSMTPDataClose), "everything is refused")
}

func TestConfigured(t *testing.T) {
	require.False(t, Configured(&setting.SMTP{}))
	require.False(t, Configured(&setting.SMTP{Host: "smtp.example.com"}))
	require.True(t, Configured(&setting.SMTP{Host: "mail.fylvo.test"}))
}
