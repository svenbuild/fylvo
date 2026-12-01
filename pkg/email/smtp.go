package email

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/wneessen/go-mail"
)

// SMTPPool sends mail over SMTP
type SMTPPool struct {
	// Deprecated
	Config SMTPConfig

	config *setting.SMTP
	ch     chan *message
	chOpen atomic.Bool
	l      logging.Logger

	// mu guards the end of ch: a send into a closed channel would end the server (Fylvo).
	mu     sync.RWMutex
	closed bool
}

// SMTPConfig is the SMTP sending configuration
type SMTPConfig struct {
	Name       string // sender name
	Address    string // sender address
	ReplyTo    string // reply-to address
	Host       string // server host name
	Port       int    // server port
	User       string // user name
	Password   string // password
	Encryption bool   // whether encryption is enabled
	Keepalive  int    // how long SMTPPool keeps a connection
}

type message struct {
	msg     *mail.Msg
	to      string
	subject string
	cid     string
	userID  int
}

// NewSMTPPool initializes a new SMTP based email sending queue.
func NewSMTPPool(config setting.Provider, logger logging.Logger) *SMTPPool {
	client := &SMTPPool{
		config: config.SMTP(context.Background()),
		ch:     make(chan *message, 30),
		l:      logger,
	}

	resetStatus()
	client.Init()
	return client
}

// NewSMTPClient creates a new SMTP send queue
// Deprecated
func NewSMTPClient(config SMTPConfig) *SMTPPool {
	client := &SMTPPool{
		Config: config,
		ch:     make(chan *message, 30),
	}

	client.Init()

	return client
}

// Send sends an email
func (client *SMTPPool) Send(ctx context.Context, to, title, body string) error {
	if !client.chOpen.Load() {
		return fmt.Errorf("SMTP pool is closed")
	}

	// ignore mailboxes that log in through QQ
	if strings.HasSuffix(to, "@login.qq.com") {
		return nil
	}

	m := mail.NewMsg()
	if err := m.FromFormat(client.config.FromName, client.config.From); err != nil {
		return err
	}
	m.ReplyToFormat(client.config.FromName, client.config.ReplyTo)
	m.To(to)
	m.Subject(title)
	m.SetMessageID()
	m.SetBodyString(mail.TypeTextHTML, body)
	return client.enqueue(ctx, &message{
		msg:     m,
		subject: title,
		to:      to,
		cid:     logging.CorrelationID(ctx).String(),
		userID:  inventory.UserIDFromContext(ctx),
	})
}

// enqueue waits while the queue is full, without keeping Close from ending it.
func (client *SMTPPool) enqueue(ctx context.Context, m *message) error {
	for {
		client.mu.RLock()
		if client.closed {
			client.mu.RUnlock()
			return ErrChanNotOpen
		}
		select {
		case client.ch <- m:
			client.mu.RUnlock()
			return nil
		default:
		}
		client.mu.RUnlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// note takes the outcome of a mail, unless the pool was replaced: with other settings it says nothing.
func (client *SMTPPool) note(err error) {
	client.mu.RLock()
	defer client.mu.RUnlock()
	if !client.closed {
		noteSent(err)
	}
}

// Close closes the send queue
func (client *SMTPPool) Close() {
	client.mu.Lock()
	defer client.mu.Unlock()
	if client.ch != nil && !client.closed {
		client.closed = true
		close(client.ch)
	}
}

// Init initializes the send queue
func (client *SMTPPool) Init() {
	go func() {
		client.l.Info("Initializing and starting SMTP email pool...")
		defer func() {
			if err := recover(); err != nil {
				client.chOpen.Store(false)
				client.l.Error("Exception while sending email: %s, queue will be reset in 10 seconds.", err)
				time.Sleep(time.Duration(10) * time.Second)
				client.Init()
			}
		}()

		opts := []mail.Option{
			mail.WithPort(client.config.Port),
			mail.WithTimeout(time.Duration(client.config.Keepalive+5) * time.Second),
			mail.WithSMTPAuth(mail.SMTPAuthAutoDiscover), mail.WithTLSPortPolicy(mail.TLSOpportunistic),
			mail.WithUsername(client.config.User), mail.WithPassword(client.config.Password),
		}
		if client.config.ForceEncryption {
			opts = append(opts, mail.WithSSL())
		}

		d, diaErr := mail.NewClient(client.config.Host, opts...)
		if diaErr != nil {
			client.note(diaErr)
			client.l.Panic("Failed to create SMTP client: %s", diaErr)
			return
		}

		client.chOpen.Store(true)

		var err error
		open := false
		for {
			select {
			case m, ok := <-client.ch:
				if !ok {
					client.l.Info("Email queue closing...")
					client.chOpen.Store(false)
					return
				}

				if !open {
					if err = d.DialWithContext(context.Background()); err != nil {
						client.note(err)
						panic(err)
					}
					open = true
				}

				l := client.l.CopyWithPrefix(fmt.Sprintf("[Cid: %s]", m.cid))
				if err := d.Send(m.msg); err != nil {
					// Check if this is an SMTP RESET error after successful delivery
					var sendErr *mail.SendError
					var errParsed = errors.As(err, &sendErr)
					if errParsed && sendErr.Reason == mail.ErrSMTPReset {
						open = false
						client.note(nil)
						l.Debug("SMTP RESET error, closing connection...")
						// https://github.com/wneessen/go-mail/issues/463
						continue // Don't treat this as a delivery failure since mail was sent
					}

					client.note(err)
					l.Warning("Failed to send email: %s, Cid=%s", err, m.cid)
				} else {
					client.note(nil)
					l.Info("Email sent to %q, title: %q.", m.to, m.subject)
				}
			// no new mail for a long time, close the SMTP connection
			case <-time.After(time.Duration(client.config.Keepalive) * time.Second):
				if open {
					if err := d.Close(); err != nil {
						client.l.Warning("Failed to close SMTP connection: %s", err)
					}
					open = false
				}
			}
		}
	}()
}
