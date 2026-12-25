package onedrive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudreve/Cloudreve/v4/ent"
	"github.com/cloudreve/Cloudreve/v4/inventory/types"
	"github.com/cloudreve/Cloudreve/v4/pkg/credmanager"
	"github.com/cloudreve/Cloudreve/v4/pkg/filemanager/fs"
	"github.com/cloudreve/Cloudreve/v4/pkg/logging"
	"github.com/cloudreve/Cloudreve/v4/pkg/request"
	"github.com/stretchr/testify/require"
)

type fixedCredential struct{ credmanager.CredManager }

func (fixedCredential) Obtain(context.Context, string) (credmanager.Credential, error) {
	return Credential{}, nil
}

// graph answers batch requests: the file "keep" cannot be deleted.
type graph struct {
	request.Client
	batches []int
}

func (g *graph) Request(_, _ string, body io.Reader, _ ...request.Option) *request.Response {
	var batch BatchRequests
	if err := json.NewDecoder(body).Decode(&batch); err != nil {
		return &request.Response{Err: err}
	}
	g.batches = append(g.batches, len(batch.Requests))
	res := BatchResponses{}
	for _, r := range batch.Requests {
		status := 204
		if r.ID == "keep" {
			status = 423
		}
		res.Responses = append(res.Responses, BatchResponse{ID: r.ID, Status: status})
	}
	raw, _ := json.Marshal(res)
	return &request.Response{Response: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}}
}

// Files that could not be deleted are reported, also if a later group of 20 went well.
func TestBatchDeleteKeepsTheErrorOfEveryGroup(t *testing.T) {
	g := &graph{}
	c := &client{
		endpoints:  &endpoints{endpointURL: "https://graph.test", driverResource: "me/drive"},
		policy:     &ent.StoragePolicy{Settings: &types.PolicySetting{}},
		httpClient: g,
		cred:       fixedCredential{},
		l:          logging.NewConsoleLogger(logging.LevelError),
	}
	files := []string{"keep"}
	for i := len(files); i < 40; i++ {
		files = append(files, fmt.Sprintf("file%d", i))
	}

	failed, err := c.BatchDelete(context.Background(), files)

	require.ErrorIs(t, err, ErrDeleteFile)
	require.Equal(t, []string{"keep"}, failed)
	require.Equal(t, []int{20, 20}, g.batches)

	g.batches = nil
	_, err = c.BatchDelete(context.Background(), nil)
	require.NoError(t, err)
	require.Empty(t, g.batches)
}

// failingClient fails for the folders and pictures in it.
type failingClient struct {
	Client
	folders map[string][]FileInfo
}

var errBusy = errors.New("too many requests")

func (f failingClient) ListChildren(_ context.Context, path string) ([]FileInfo, error) {
	if children, ok := f.folders[path]; ok {
		return children, nil
	}
	return nil, errBusy
}

func (f failingClient) GetThumbURL(context.Context, string) (string, error) { return "", errBusy }

type picture struct{ fs.Entity }

func (picture) Source() string { return "a.jpg" }

// An import of a folder that cannot be read fails, it does not end as an empty one.
func TestListReportsAnUnreadableSource(t *testing.T) {
	d := &Driver{l: logging.NewConsoleLogger(logging.LevelError), client: failingClient{folders: map[string][]FileInfo{
		"readable": {{Name: "a.txt"}, {Name: "locked", Folder: &folder{}}, {Name: "b.txt"}},
	}}}
	_, err := d.List(context.Background(), "missing", func(int) {}, true)
	require.ErrorIs(t, err, errBusy)

	found, err := d.List(context.Background(), "readable", func(int) {}, true)
	require.NoError(t, err)
	require.Len(t, found, 3)
}

func TestThumbReportsItsError(t *testing.T) {
	_, err := (&Driver{client: failingClient{}}).Thumb(context.Background(), nil, "jpg", picture{})
	require.ErrorIs(t, err, errBusy)
}
