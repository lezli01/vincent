package apiclient_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/lezli01/vincent/internal/agent"
	"github.com/lezli01/vincent/internal/agent/agenttest"
	"github.com/lezli01/vincent/internal/agent/claude"
	"github.com/lezli01/vincent/internal/api"
	"github.com/lezli01/vincent/internal/apiclient"
	"github.com/lezli01/vincent/internal/chatrun"
	"github.com/lezli01/vincent/internal/config"
	"github.com/lezli01/vincent/internal/gitx"
	"github.com/lezli01/vincent/internal/store"
	"github.com/lezli01/vincent/internal/store/storetest"
	"github.com/lezli01/vincent/internal/testrepo"
	"github.com/lezli01/vincent/internal/testutil/wait"
	"github.com/lezli01/vincent/internal/worktree"
)

// TestChatWorkOverTheWire is task 175's three routes against the real
// handlers and a real chat runner, which is what holds the client's types to
// the server's: the list and the board's count while the turn waits, the
// details of running work, a stop, and the details once it has ended.
func TestChatWorkOverTheWire(t *testing.T) {
	dataDir := t.TempDir()
	st, err := storetest.Open(filepath.Join(dataDir, "chatwork.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := t.Context()
	repo := testrepo.Init(t, "main")
	project := &store.Project{Name: "proj", Path: repo, DefaultBranch: "main"}
	if err := st.CreateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKEAGENT_SCENARIO", "background")
	t.Setenv("FAKEAGENT_BACKGROUND_MS", "120000")
	fake := agenttest.BuildFakeAgent(t)
	reg := agent.NewRegistry(claude.New(func() string { return fake }))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	chats := chatrun.New(chatrun.Deps{Store: st, Config: config.Default, Agents: reg, DataDir: dataDir, Logger: log})
	chats.Start(ctx)
	t.Cleanup(chats.Stop)
	s := api.New(api.Deps{
		Token: testToken, Config: config.Default, StartedAt: time.Now(),
		ListenAddr: "127.0.0.1:0", RequestStop: func() {}, Logger: log, Dirs: config.Dirs{Data: dataDir},
		Store: st, Agents: reg, Catalog: agent.NewCatalogCache(reg), Chats: chats,
		Git: gitx.New(), Worktrees: worktree.NewManager(gitx.New(), dataDir), WakeRunner: func() {},
	})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	client := apiclient.New(ts.URL, testToken)

	if !slices.Contains(store.ChatEventTypes(), apiclient.EventChatWork) || chatrun.WorkChunk != apiclient.ChatWorkChunk {
		t.Error("the client's names for the signals are not the server's")
	}

	chat, err := client.CreateChat(ctx, apiclient.CreateChatRequest{ProjectID: project.ID, Title: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if w, err := client.ChatWork(ctx, chat.ID); err != nil || len(w.Items) != 0 || w.Waiting {
		t.Fatalf("an idle chat's work = %+v, %v", w, err)
	}
	if _, err := client.SendChat(ctx, chat.ID, "run the suite"); err != nil {
		t.Fatal(err)
	}
	var work *apiclient.ChatWork
	wait.Until(t, "the turn to wait on its work", func() bool {
		work, err = client.ChatWork(ctx, chat.ID)
		return err == nil && work.Waiting
	})
	if len(work.Items) != 1 || work.TurnID == 0 {
		t.Fatalf("work = %+v", work)
	}
	it := work.Items[0]
	if it.Kind != apiclient.WorkCommand || it.Title == "" || !it.Background || !it.CanStop || it.StartedAt.IsZero() {
		t.Errorf("item = %+v", it)
	}
	got, _, err := client.GetChat(ctx, chat.ID)
	if err != nil || got.WaitingOn != 1 {
		t.Errorf("chat waiting_on = %+v, %v", got, err)
	}
	list, err := client.ListChats(ctx, apiclient.ListChatsOptions{ProjectID: project.ID})
	if err != nil || len(list) != 1 || list[0].WaitingOn != 1 {
		t.Errorf("listed chats = %+v, %v; want waiting_on 1", list, err)
	}

	call, err := client.ChatCall(ctx, chat.ID, 1, it.CallID)
	if err != nil || call.State != apiclient.WorkRunning || call.Output != "ok  fake/pkg  0.1s\n" || !call.CanStop || call.StartedAt == nil {
		t.Fatalf("running details = %+v, %v", call, err)
	}

	conflict := func(callID string) {
		t.Helper()
		var apiErr *apiclient.Error
		if err := client.StopChatWork(ctx, chat.ID, callID); !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict {
			t.Errorf("stopping %q = %v, want a 409", callID, err)
		}
	}
	conflict("toolu_other")
	if err := client.StopChatWork(ctx, chat.ID, it.CallID); err != nil {
		t.Fatalf("StopChatWork: %v", err)
	}
	wait.Until(t, "the chat to be idle", func() bool {
		got, _, err = client.GetChat(ctx, chat.ID)
		return err == nil && got.State == "idle"
	})
	if got.WaitingOn != 0 {
		t.Errorf("waiting_on after the turn = %d", got.WaitingOn)
	}
	conflict(it.CallID)
	call, err = client.ChatCall(ctx, chat.ID, 1, it.CallID)
	if err != nil || call.State != "stopped" || call.Output != "ok  fake/pkg  0.1s\n" || call.CanStop {
		t.Errorf("details after the turn = %+v, %v", call, err)
	}
	var apiErr *apiclient.Error
	if _, err := client.ChatCall(ctx, chat.ID, 1, "toolu_other"); !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("details of no call = %v, want a 404", err)
	}
}
