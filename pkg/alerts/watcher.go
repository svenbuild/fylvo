package alerts

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/group"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/checksums"
	"github.com/cloudreve/Cloudreve/v4/pkg/email"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"modernc.org/sqlite"
)

const (
	checkEvery = 5 * time.Minute
	// What reads more from the database.
	checkHourly = time.Hour
	lastTasks   = 500
	sendTimeout = 10 * time.Second
)

type (
	recipient struct {
		email  string
		german bool
	}

	watcher struct {
		dep dependency.Dep
		l   logging.Logger
		*book

		lastError    atomic.Int64 // Unix time of the last serious database error
		failingSince time.Time
		hourlyAt     time.Time
		// Known from a time when the database worked.
		recipients []recipient
		site, url  string
	}
)

var current atomic.Pointer[watcher]

// Start begins to watch. It ends with ctx; the returned channel is closed then.
func Start(ctx context.Context, dep dependency.Dep) <-chan struct{} {
	w := newWatcher(dep)
	current.Store(w)
	serializer.OnError = w.noteError
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(checkEvery)
		defer ticker.Stop()
		for {
			w.check(ctx, time.Now())
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}

// Active lists the problems that are not solved, the newest first.
func Active(ctx context.Context) []Alert {
	w := current.Load()
	if w == nil || !w.dep.SettingProvider().AdminAlertsEnabled(ctx) {
		return nil
	}
	return w.open()
}

func newWatcher(dep dependency.Dep) *watcher {
	w := &watcher{dep: dep, l: dep.Logger().CopyWithPrefix("[Alerts]"), book: openBook(util.DataPath("alerts.json"))}
	// A restart solves nothing.
	if e := w.entries[Database]; e != nil && e.Open && !e.Seen.IsZero() {
		w.lastError.Store(e.Seen.Unix())
	}
	return w
}

// noteError looks for errors that tell of a damaged or unusable database file.
func (w *watcher) noteError(err error) {
	if seriousDBError(err) {
		w.lastError.Store(time.Now().Unix())
	}
}

func seriousDBError(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code() & 0xff {
	case 8, 10, 11, 13, 14, 26: // READONLY, IOERR, CORRUPT, FULL, CANTOPEN, NOTADB
		return true
	}
	return false
}

func (w *watcher) check(ctx context.Context, now time.Time) {
	if !w.dep.SettingProvider().AdminAlertsEnabled(ctx) {
		return
	}

	if free, total, err := diskSpace(util.DataPath(".")); err == nil {
		w.tell(ctx, Disk, diskState(free, total), now)
	}

	w.tell(ctx, Checksum, w.checksumState(ctx), now)

	failingFor := w.databaseFailing(ctx, now)
	if ctx.Err() != nil {
		return
	}
	lastError := time.Unix(w.lastError.Load(), 0)
	w.tell(ctx, Database, databaseState(failingFor, now.Sub(lastError)), now)
	if lastError.Unix() != 0 {
		w.saw(Database, lastError)
	}

	if failingFor > 0 || now.Sub(w.hourlyAt) < checkHourly {
		return
	}
	w.hourlyAt = now
	if tasks, err := w.finishedTasks(ctx); err == nil {
		w.tell(ctx, Queue, queueState(tasks, now), now)
	}
	if err := w.loadRecipients(ctx); err != nil {
		w.l.Warning("Failed to list the admins: %s", err)
	}
	w.tell(ctx, Mail, w.mailState(ctx), now)
}

// databaseFailing returns for how long the database did not answer.
func (w *watcher) databaseFailing(ctx context.Context, now time.Time) time.Duration {
	askCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err := w.dep.DBClient().Setting.Query().Exist(askCtx)
	if err == nil {
		w.failingSince = time.Time{}
		return 0
	}
	if seriousDBError(err) {
		w.lastError.Store(now.Unix())
	}
	if w.failingSince.IsZero() {
		w.failingSince = now
	}
	return max(now.Sub(w.failingSince), 1)
}

func (w *watcher) finishedTasks(ctx context.Context) ([]finished, error) {
	tasks, err := w.dep.DBClient().Task.Query().
		Order(ent.Desc(task.FieldID)).Limit(lastTasks).
		Select(task.FieldID, task.FieldType, task.FieldStatus, task.FieldUpdatedAt).
		All(ctx)
	if err != nil {
		return nil, err
	}
	var res []finished
	for _, t := range tasks {
		if t.Status == task.StatusCompleted || t.Status == task.StatusError {
			res = append(res, finished{kind: t.Type, failed: t.Status == task.StatusError, at: t.UpdatedAt})
		}
	}
	return res, nil
}

func (w *watcher) loadRecipients(ctx context.Context) error {
	client := w.dep.DBClient()
	groups, err := client.Group.Query().All(ctx)
	if err != nil {
		return err
	}
	var admins []int
	for _, g := range groups {
		if g.Permissions != nil && g.Permissions.Enabled(int(types.GroupPermissionIsAdmin)) {
			admins = append(admins, g.ID)
		}
	}
	users, err := client.User.Query().
		Where(user.StatusEQ(user.StatusActive), user.HasGroupWith(group.IDIn(admins...))).All(ctx)
	if err != nil {
		return err
	}
	w.recipients = nil
	for _, u := range users {
		german := u.Settings != nil && strings.HasPrefix(strings.ToLower(u.Settings.Language), "de")
		w.recipients = append(w.recipients, recipient{email: u.Email, german: german})
	}
	settings := w.dep.SettingProvider()
	w.site, w.url = settings.SiteBasic(ctx).Name, settings.SiteURL(ctx).String()
	return nil
}

// checksumState: switched off, nothing is looked after and so nothing is told. An open
// alert ends with the one write that notes it; after that note writes nothing.
func (w *watcher) checksumState(ctx context.Context) State {
	damaged, known := checksums.Damaged()
	switch {
	case !w.dep.SettingProvider().ChecksumsEnabled(ctx):
		return Fine
	case !known:
		return Unknown
	case damaged:
		return Broken
	}
	return Fine
}

// mailState: after a restart nothing is known until the next mail.
func (w *watcher) mailState(ctx context.Context) State {
	switch {
	case !email.Configured(w.dep.SettingProvider().SMTP(ctx)) || email.Sent():
		return Fine
	case email.Failing():
		return Broken
	}
	return Unknown
}

// tell notes the result of a check and mails a problem to the admins, once.
func (w *watcher) tell(ctx context.Context, kind Kind, state State, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	if w.note(kind, state, now) {
		w.l.Warning("The server needs help: %s", mailTexts[kind].en.title)
	}
	if kind == Mail || !w.due(kind, now) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if !email.Configured(w.dep.SettingProvider().SMTP(ctx)) {
		return
	}
	// Those known from before are told when the database does not answer.
	if len(w.recipients) == 0 || w.failingSince.IsZero() {
		if err := w.loadRecipients(ctx); err != nil {
			w.l.Warning("Failed to list the admins: %s", err)
		}
	}
	handedOver := false
	for _, to := range w.recipients {
		title, body := mailFor(kind, to.german, w.site, w.url)
		if err := w.dep.EmailClient(ctx).Send(context.WithValue(ctx, inventory.UserCtx{}, &ent.User{}), to.email, title, body); err != nil {
			w.l.Warning("Failed to tell an admin by mail: %s", err)
			continue
		}
		handedOver = true
	}
	if handedOver {
		w.mailed(kind)
	}
}
