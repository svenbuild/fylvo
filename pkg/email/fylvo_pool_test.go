package email

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/stretchr/testify/require"
	"github.com/wneessen/go-mail"
)

func testPool(size int) *SMTPPool {
	client := &SMTPPool{config: &setting.SMTP{From: "a@fylvo.test"}, ch: make(chan *message, size),
		l: logging.NewConsoleLogger(logging.LevelError)}
	client.chOpen.Store(true)
	return client
}

func TestSendIntoAClosedPool(t *testing.T) {
	client := testPool(1)
	require.NoError(t, client.Send(context.Background(), "b@fylvo.test", "1", ""))
	client.Close()
	client.Close()
	require.ErrorIs(t, client.Send(context.Background(), "b@fylvo.test", "2", ""), ErrChanNotOpen)
	require.Len(t, client.ch, 1, "what was accepted is still sent")
}

func TestAReplacedPoolSaysNothing(t *testing.T) {
	t.Cleanup(func() { status.Store(working) })
	client := testPool(1)
	client.note(&mail.SendError{Reason: mail.ErrSMTPMailFrom})
	require.True(t, Failing())
	client.Close()
	status.Store(working)
	client.note(&mail.SendError{Reason: mail.ErrSMTPMailFrom})
	require.False(t, Failing())
}

func TestSendWhileThePoolIsReplaced(t *testing.T) {
	for range 200 {
		client := testPool(4)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { _ = client.Send(context.Background(), "b@fylvo.test", "1", "") })
		}
		client.Close()
		wg.Wait()
	}
}

func TestSendIntoAFullPool(t *testing.T) {
	client := testPool(1)
	require.NoError(t, client.Send(context.Background(), "b@fylvo.test", "1", ""))
	ended, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, client.Send(ended, "b@fylvo.test", "2", ""), context.DeadlineExceeded)

	waiting := make(chan error)
	go func() { waiting <- client.Send(context.Background(), "b@fylvo.test", "3", "") }()
	<-client.ch
	require.NoError(t, <-waiting)
}
