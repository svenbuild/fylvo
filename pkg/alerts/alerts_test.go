package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudreve/Cloudreve/v4/application/dependency"
	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/enttest"
	"github.com/cloudreve/Cloudreve/v4/ent/task"
	"github.com/cloudreve/Cloudreve/v4/ent/user"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/cache"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/serializer"
	"github.com/cloudreve/Cloudreve/v4/pkg/setting"
	"github.com/cloudreve/Cloudreve/v4/pkg/util"
	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"
)

func TestEachProblemIsToldOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.json")
	b := openBook(path)
	now := time.Now()
	require.False(t, b.note(Disk, Fine, now))
	require.False(t, b.note(Disk, Unknown, now))
	require.True(t, b.note(Disk, Broken, now))
	for range 100 {
		now = now.Add(time.Hour)
		require.False(t, b.note(Disk, Broken, now), "not again while it lasts")
		require.False(t, b.note(Disk, Unknown, now))
	}
	b = openBook(path)
	require.False(t, b.note(Disk, Broken, now), "not again after a restart")
	require.Len(t, b.open(), 1)

	// Solved and back: told anew, but once a day at most.
	require.True(t, b.note(Mail, Broken, now))
	require.Equal(t, Mail, b.open()[0].Kind, "the newest first")
	require.False(t, b.note(Mail, Fine, now.Add(time.Minute)))
	require.Len(t, b.open(), 1)
	told := 0
	for i := range 24 * 60 * 3 {
		state := Broken
		if i%2 == 0 {
			state = Fine
		}
		if b.note(Mail, state, now.Add(time.Duration(i)*time.Minute)) {
			told++
		}
	}
	require.Equal(t, 2, told, "three days of back and forth")
}

// A problem that returns within a day is in the web app at once, and told when the day is over.
func TestAProblemThatReturns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.json")
	b := openBook(path)
	now := time.Now()
	require.True(t, b.note(Disk, Broken, now))
	require.False(t, b.note(Disk, Fine, now.Add(time.Hour)))
	require.Empty(t, b.open())
	require.False(t, b.note(Disk, Broken, now.Add(2*time.Hour)))
	require.Equal(t, []Alert{{Kind: Disk, Since: now.UTC()}}, b.open())
	b = openBook(path)
	require.False(t, b.note(Disk, Broken, now.Add(23*time.Hour)))
	require.Len(t, b.open(), 1)
	require.True(t, b.note(Disk, Broken, now.Add(24*time.Hour)))
	require.Equal(t, now.Add(24*time.Hour).UTC(), b.open()[0].Since, "new for the web app too")
	require.False(t, b.note(Disk, Broken, now.Add(72*time.Hour)))
}

func TestWhatCannotBeNotedIsMailedLater(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gone")
	b := openBook(filepath.Join(dir, "alerts.json"))
	now := time.Now()
	b.note(Disk, Broken, now)
	require.Len(t, b.open(), 1, "the web app shows it")
	require.False(t, b.due(Disk, now), "a server that starts again and again would mail each time")
	require.True(t, b.due(Disk, now.Add(time.Hour)))
	b.mailed(Disk)
	require.False(t, b.due(Disk, now.Add(48*time.Hour)), "once")

	// It can be written again.
	b.note(Queue, Broken, now)
	require.False(t, b.due(Queue, now))
	require.NoError(t, os.Mkdir(dir, 0700))
	b.note(Queue, Broken, now.Add(5*time.Minute))
	require.True(t, b.due(Queue, now.Add(5*time.Minute)))
	require.Len(t, openBook(filepath.Join(dir, "alerts.json")).open(), 2)
}

func TestBrokenBook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alerts.json")
	for _, content := range []string{"", "null", "{", `{"disk":null}`, "[]"} {
		require.NoError(t, os.WriteFile(path, []byte(content), 0600))
		require.True(t, openBook(path).note(Disk, Broken, time.Now()), content)
	}
}

func TestDiskState(t *testing.T) {
	const gb = 1 << 30
	for _, c := range []struct {
		free, total uint64
		want        State
	}{
		{0, 0, Unknown},
		{4 * gb, 100 * gb, Broken},
		{6 * gb, 100 * gb, Unknown},
		{8 * gb, 100 * gb, Fine},
		{19 * gb, 20000 * gb, Broken},
		{25 * gb, 20000 * gb, Unknown},
		{31 * gb, 20000 * gb, Fine},
	} {
		require.Equal(t, c.want, diskState(c.free, c.total), "%+v", c)
	}
	free, total, err := diskSpace(t.TempDir())
	require.NoError(t, err)
	require.Positive(t, total)
	require.LessOrEqual(t, free, total)
}

func TestQueueState(t *testing.T) {
	now := time.Now()
	list := func(spec string, kind string, at time.Time) (res []finished) {
		for _, c := range spec {
			res = append(res, finished{kind: kind, failed: c == 'x', at: at})
		}
		return res
	}
	require.Equal(t, Fine, queueState(nil, now))
	require.Equal(t, Fine, queueState(list("xxxxxxxxx", "a", now), now))
	require.Equal(t, Broken, queueState(list("xxxxxxxxxx", "a", now), now))
	require.Equal(t, Fine, queueState(list(".xxxxxxxxxxx", "a", now), now), "solved")
	require.Equal(t, Fine, queueState(append(list("xxxxxx", "a", now), list("xxxxxx", "b", now)...), now))
	require.Equal(t, Fine, queueState(list("xxxxxxxxxx", "a", now.Add(-25*time.Hour)), now))
	require.Equal(t, Broken, queueState(append(list("..........", "b", now), list("xxxxxxxxxx", "a", now)...), now))
}

func TestDatabaseState(t *testing.T) {
	const never = 1000000 * time.Hour
	require.Equal(t, Fine, databaseState(0, never))
	require.Equal(t, Unknown, databaseState(time.Minute, never), "a busy disk")
	require.Equal(t, Broken, databaseState(5*time.Minute, never))
	require.Equal(t, Broken, databaseState(0, time.Minute))
	require.Equal(t, Unknown, databaseState(0, 2*time.Hour))
	require.Equal(t, Fine, databaseState(0, 25*time.Hour))
}

func TestSeriousDBError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fylvo.db")
	require.NoError(t, os.WriteFile(path, []byte(strings.Repeat("not a database ", 100)), 0600))
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec("SELECT * FROM sqlite_master")
	require.Error(t, err)
	require.True(t, seriousDBError(serializer.NewError(serializer.CodeDBError, "failed", fmt.Errorf("list: %w", err))))

	other, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer other.Close()
	_, err = other.Exec("SELECT * FROM nothing")
	require.Error(t, err)
	require.False(t, seriousDBError(err))
	require.False(t, seriousDBError(nil))
}

type sentMail struct{ to, title, body string }

type fakeMail struct {
	sent    []sentMail
	refuses bool
}

func (f *fakeMail) Close() {}
func (f *fakeMail) Send(_ context.Context, to, title, body string) error {
	if f.refuses {
		return errors.New("SMTP pool is closed")
	}
	f.sent = append(f.sent, sentMail{to, title, body})
	return nil
}

func newTestWatcher(t *testing.T) (*watcher, *fakeMail, *ent.Client) {
	t.Chdir(t.TempDir())
	util.UseWorkingDir = true
	t.Cleanup(func() { util.UseWorkingDir = false })
	logger := logging.NewConsoleLogger(logging.LevelError)
	kv := cache.NewMemoStore("", logger)
	client := enttest.Open(t, "sqlite3", filepath.Join(t.TempDir(), "fylvo.db"))
	t.Cleanup(func() { _ = client.Close() })
	client, err := inventory.InitializeDBClient(logger, client, kv, "4.19.1")
	require.NoError(t, err)
	mail := &fakeMail{}
	dep := dependency.NewDependency(
		dependency.WithLogger(logger),
		dependency.WithConfigPath(filepath.Join(t.TempDir(), "conf.ini")),
		dependency.WithDbClient(client),
		dependency.WithKV(kv),
		dependency.WithEmailClient(mail),
	)
	return newWatcher(dep), mail, client
}

func TestWatcher(t *testing.T) {
	w, mail, client := newTestWatcher(t)
	ctx := context.Background()
	set := func(name, value string) {
		require.NoError(t, w.dep.SettingClient().Set(ctx, map[string]string{name: value}))
		require.NoError(t, w.dep.KV().Delete(setting.KvSettingPrefix, name))
	}
	addUser := func(email, language string, groupID int, status user.Status) {
		require.NoError(t, client.User.Create().SetEmail(email).SetNick(email).SetStatus(status).SetGroupID(groupID).
			SetSettings(&types.UserSetting{Language: language}).Exec(ctx))
	}
	addUser("admin@fylvo.test", "de-DE", 1, user.StatusActive)
	addUser("second@fylvo.test", "en-US", 1, user.StatusActive)
	addUser("gone@fylvo.test", "en-US", 1, user.StatusManualBanned)
	addUser("user@fylvo.test", "en-US", 2, user.StatusActive)
	for range 10 {
		require.NoError(t, client.Task.Create().SetType("media_meta").SetStatus(task.StatusError).SetCorrelationID(uuid.Must(uuid.NewV4())).
			SetPublicState(&types.TaskPublicState{}).Exec(ctx))
	}
	// Whatever the disk of the test is like.
	check := func(now time.Time) {
		w.check(ctx, now)
		w.mu.Lock()
		delete(w.entries, Disk)
		w.mu.Unlock()
	}

	current.Store(w)
	t.Cleanup(func() { current.Store(nil) })
	now := time.Now()
	set(inventory.AdminAlertsSetting, "0")
	check(now)
	require.Empty(t, w.open(), "switched off")

	set(inventory.AdminAlertsSetting, "1")
	check(now)
	require.Len(t, Active(ctx), 1)
	require.Equal(t, Queue, Active(ctx)[0].Kind)
	require.Empty(t, mail.sent, "no mail server is set up")
	set(inventory.AdminAlertsSetting, "0")
	require.Empty(t, Active(ctx))
	set(inventory.AdminAlertsSetting, "1")

	// The database fails from now on: the admins known from before are told.
	set("smtpHost", "mail.fylvo.test")
	require.NoError(t, w.loadRecipients(ctx))
	w.noteError(serializer.NewError(serializer.CodeDBError, "", fmt.Errorf("sql: no rows")))
	check(now.Add(6 * time.Minute))
	require.Empty(t, mail.sent)
	w.lastError.Store(now.Unix())
	for i := range 10 {
		check(now.Add(time.Duration(7+i) * time.Minute))
	}
	require.Len(t, mail.sent, 2)
	byName := map[string]sentMail{mail.sent[0].to: mail.sent[0], mail.sent[1].to: mail.sent[1]}
	require.Contains(t, byName["admin@fylvo.test"].title, "Die Datenbank meldet Fehler")
	require.Contains(t, byName["second@fylvo.test"].title, "The database reports errors")
	require.Len(t, Active(ctx), 2)

	// A task of that kind works again, the database had no error for a day.
	require.NoError(t, client.Task.Create().SetType("media_meta").SetStatus(task.StatusCompleted).SetCorrelationID(uuid.Must(uuid.NewV4())).
		SetPublicState(&types.TaskPublicState{}).Exec(ctx))
	check(now.Add(25 * time.Hour))
	require.Empty(t, Active(ctx))
	require.Len(t, mail.sent, 2)

	// No answer at all.
	require.NoError(t, client.Close())
	check(now.Add(50 * time.Hour))
	require.Empty(t, w.open(), "one failure is none")
	check(now.Add(50*time.Hour + 6*time.Minute))
	require.Equal(t, Database, w.open()[0].Kind)
	require.Len(t, mail.sent, 4)
}

func TestWhoIsNoAdminAnyMoreGetsNoMail(t *testing.T) {
	w, mail, client := newTestWatcher(t)
	ctx := context.Background()
	for name, value := range map[string]string{"smtpHost": "mail.fylvo.test", "siteURL": "http://["} {
		require.NoError(t, w.dep.SettingClient().Set(ctx, map[string]string{name: value}))
		require.NoError(t, w.dep.KV().Delete(setting.KvSettingPrefix, name))
	}
	for _, email := range []string{"admin@fylvo.test", "former@fylvo.test"} {
		require.NoError(t, client.User.Create().SetEmail(email).SetNick(email).SetStatus(user.StatusActive).SetGroupID(1).Exec(ctx))
	}
	require.NoError(t, w.loadRecipients(ctx), "also with an address of the site that is none")
	require.NoError(t, client.User.Update().Where(user.EmailEQ("former@fylvo.test")).SetGroupID(2).Exec(ctx))
	w.tell(ctx, Database, Broken, time.Now())
	require.Len(t, mail.sent, 1)
	require.Equal(t, "admin@fylvo.test", mail.sent[0].to)
}

func TestRefusedMailsAreSentLater(t *testing.T) {
	w, mail, client := newTestWatcher(t)
	ctx, now := context.Background(), time.Now()
	require.NoError(t, w.dep.SettingClient().Set(ctx, map[string]string{"smtpHost": "mail.fylvo.test"}))
	for _, email := range []string{"a@fylvo.test", "b@fylvo.test"} {
		require.NoError(t, client.User.Create().SetEmail(email).SetNick(email).SetStatus(user.StatusActive).SetGroupID(1).Exec(ctx))
	}
	restart := func() { w = newWatcher(w.dep) }
	mail.refuses = true
	restart()
	w.tell(ctx, Disk, Broken, now)
	w.tell(ctx, Queue, Broken, now)
	require.Empty(t, mail.sent)

	// In the next round, also when that is after a restart. Not what was solved before.
	restart()
	mail.refuses = false
	w.tell(ctx, Queue, Fine, now)
	for range 3 {
		w.tell(ctx, Disk, Broken, now)
		require.Len(t, mail.sent, 2)
		restart()
	}
}

func TestARestartSolvesNoDatabaseError(t *testing.T) {
	w, _, _ := newTestWatcher(t)
	ctx, now := context.Background(), time.Now()
	isOpen := func(at time.Duration) bool {
		w.check(ctx, now.Add(at))
		return w.isOpen(Database)
	}
	w.lastError.Store(now.Unix())
	require.True(t, isOpen(0))
	w.lastError.Store(now.Add(50 * time.Minute).Unix())
	require.True(t, isOpen(50*time.Minute))

	w = newWatcher(w.dep)
	require.True(t, isOpen(time.Hour))
	w.lastError.Store(now.Add(2 * time.Hour).Unix())
	require.True(t, isOpen(2*time.Hour))
	// Restarted every day, it is solved too.
	w = newWatcher(w.dep)
	require.True(t, isOpen(25*time.Hour+50*time.Minute))
	w = newWatcher(w.dep)
	require.False(t, isOpen(26*time.Hour+time.Minute))
	require.False(t, newWatcher(w.dep).isOpen(Database))
}

func TestARestartSolvesNoMailError(t *testing.T) {
	w, _, _ := newTestWatcher(t)
	ctx := context.Background()
	require.Equal(t, Fine, w.mailState(ctx), "no mail server is set up")
	require.NoError(t, w.dep.SettingClient().Set(ctx, map[string]string{"smtpHost": "mail.fylvo.test"}))
	require.NoError(t, w.dep.KV().Delete(setting.KvSettingPrefix, "smtpHost"))
	require.Equal(t, Unknown, w.mailState(ctx))
}

func TestChecksumState(t *testing.T) {
	w, _, _ := newTestWatcher(t)
	ctx := context.Background()
	require.Equal(t, Fine, w.checksumState(ctx), "switched off")
	require.NoError(t, w.dep.SettingClient().Set(ctx, map[string]string{inventory.ChecksumsSetting: "1"}))
	require.NoError(t, w.dep.KV().Delete(setting.KvSettingPrefix, inventory.ChecksumsSetting))
	require.Equal(t, Unknown, w.checksumState(ctx), "nothing was read yet")
}

func TestSwitchedOffTheAlertEndsWithOneWrite(t *testing.T) {
	w, _, _ := newTestWatcher(t)
	now := time.Now()
	require.True(t, w.note(Checksum, Broken, now))
	w.tell(t.Context(), Checksum, w.checksumState(t.Context()), now)
	require.False(t, w.isOpen(Checksum))
	require.NoError(t, os.Remove(w.path), "it was written")
	for range 3 {
		w.tell(t.Context(), Checksum, w.checksumState(t.Context()), now)
	}
	require.NoFileExists(t, w.path, "and is not written again")
}

func TestMails(t *testing.T) {
	for _, kind := range []Kind{Disk, Queue, Database, Mail} {
		for _, german := range []bool{true, false} {
			title, body := mailFor(kind, german, "A & B", "https://cloud.fylvo.test/?a=1&b=2")
			require.True(t, strings.HasPrefix(title, "A & B: ") && len(title) > 12, title)
			require.Contains(t, body, "https://cloud.fylvo.test/?a=1&amp;b=2")
		}
	}
}
