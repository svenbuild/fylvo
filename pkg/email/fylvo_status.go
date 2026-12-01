package email

import (
	"errors"
	"strings"
	"sync/atomic"

	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/wneessen/go-mail"
)

// Fylvo: whether mails leave the server, for the messages to the admins.

const (
	unknown int32 = iota
	working
	failing

	// So many messages refused in a row are no verdict on one of them any more.
	refusedInRow = 3
)

var (
	status   atomic.Int32
	verdicts atomic.Int32
)

// resetStatus is for new settings.
func resetStatus() {
	status.Store(unknown)
	verdicts.Store(0)
}

// Failing tells whether the last mail was lost.
func Failing() bool {
	return status.Load() == failing
}

// Sent tells whether the last mail left the server with the settings as they are.
func Sent() bool {
	return status.Load() == working
}

// Configured tells whether an admin set up a mail server.
func Configured(c *setting.SMTP) bool {
	return c.Host != "" && !strings.HasSuffix(c.Host, ".example.com")
}

// noteSent takes the outcome of one mail. An address that does not exist, "try again later" and
// the verdict on a single message are no fault of the settings.
func noteSent(err error) {
	var sendErr *mail.SendError
	switch {
	case err == nil:
		status.Store(working)
		verdicts.Store(0)
	case errors.As(err, &sendErr):
		switch {
		case sendErr.Reason == mail.ErrSMTPRcptTo || sendErr.Reason == mail.ErrGetRcpts || sendErr.IsTemp():
		case sendErr.Reason != mail.ErrConnCheck && sendErr.Reason != mail.ErrSMTPMailFrom && verdicts.Add(1) < refusedInRow:
		default:
			status.Store(failing)
		}
	default:
		status.Store(failing)
	}
}
