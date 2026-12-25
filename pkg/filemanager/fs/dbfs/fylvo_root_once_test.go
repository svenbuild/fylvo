package dbfs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/ent/file"
	"github.com/cloudreve/Cloudreve/v4/inventory"
	"github.com/stretchr/testify/require"
)

func (e *sharedFolderEnv) roots(owner *ent.User) int {
	return e.client.File.Query().Where(file.OwnerID(owner.ID), file.FileChildrenIsNil(), file.Name(inventory.RootFolderName)).CountX(e.ctx)
}

// The first requests of a new account come at the same moment: the web app asks for several things at once.
func TestTheFirstRequestsMakeOneRootFolder(t *testing.T) {
	e := newSharedFolderEnv(t)
	const requests = 8
	for _, address := range []string{"cloudreve://my", "cloudreve://shared_with_me"} {
		account := e.newUser("new " + address[len("cloudreve://"):])
		require.Zero(t, e.roots(account))
		// All of them have looked for the folder before the first one makes it.
		var looked atomic.Int64
		all := make(chan struct{})
		e.client.File.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
			return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
				v, err := next.Query(ctx, q)
				if n := looked.Add(1); n < requests {
					<-all
				} else if n == requests {
					close(all)
				}
				return v, err
			})
		}))
		var done sync.WaitGroup
		for i := 0; i < requests; i++ {
			f := e.as(account)
			done.Add(1)
			go func() {
				defer done.Done()
				_, _, _ = f.List(e.ctx, e.uri(address))
			}()
		}
		done.Wait()
		require.Equal(t, 1, e.roots(account), address)
	}
}

// A database that fails for a moment says nothing about whether the folder is there.
func TestAFailedLookMakesNoSecondRootFolder(t *testing.T) {
	e := newSharedFolderEnv(t)
	require.Equal(t, 1, e.roots(e.owner))
	fail := true
	e.client.File.Intercept(ent.InterceptFunc(func(next ent.Querier) ent.Querier {
		return ent.QuerierFunc(func(ctx context.Context, q ent.Query) (ent.Value, error) {
			if fail {
				fail = false
				return nil, errors.New("disk I/O error")
			}
			return next.Query(ctx, q)
		})
	}))
	for _, address := range []string{"cloudreve://my", "cloudreve://shared_with_me"} {
		fail = true
		_, _, err := e.as(e.owner).List(e.ctx, e.uri(address))
		require.Error(t, err, address)
		require.Equal(t, 1, e.roots(e.owner), address)
	}
}
