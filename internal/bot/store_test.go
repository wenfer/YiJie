package bot

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/db"
)

func setupBotTestDB(t *testing.T) (*config.Manager, *db.DB) {
	t.Helper()
	tmp := t.TempDir()
	cfgMgr, err := config.NewManager(filepath.Join(tmp, "cfg"), filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(cfgMgr.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return cfgMgr, database
}

func TestStoreBotCRUDAndEncryptedCredentials(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupBotTestDB(t)
	store := NewStore(database.DB, cfgMgr)

	// Verify foreign_key_check is clean after migration 017.
	rows, err := database.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatalf("unexpected foreign_key_check violation after migration 017")
	}

	const rawToken = "123456:SECRET-BOT-TOKEN-XYZ"
	const rawWebhookSec = "wh-secret-999"
	created, err := store.CreateBot(ctx, CreateBotInput{
		Name:      "家庭 TG 助手",
		Platform:  PlatformTelegram,
		Transport: TransportLongPoll,
		Credentials: BotCredentials{
			BotToken:      rawToken,
			WebhookSecret: rawWebhookSec,
		},
		Settings: BotSettings{
			DefaultAutonomyMode: "auto",
		},
	})
	if err != nil {
		t.Fatalf("CreateBot failed: %v", err)
	}
	if !created.HasCredentials || created.Platform != PlatformTelegram || created.Transport != TransportLongPoll {
		t.Fatalf("unexpected created bot view: %+v", created)
	}
	if strings.Contains(created.CredentialSummary, rawToken) || strings.Contains(created.CredentialSummary, "SECRET-BOT-TOKEN-XYZ") {
		t.Fatalf("bot view leaked raw bot token in CredentialSummary: %s", created.CredentialSummary)
	}

	// Raw DB column must NOT contain plaintext secret.
	var enc string
	if err := database.QueryRowContext(ctx, `SELECT credentials_enc FROM im_bots WHERE id = ?`, created.ID).Scan(&enc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(enc, rawToken) || strings.Contains(enc, rawWebhookSec) {
		t.Fatalf("credentials_enc leaked plaintext token in SQLite")
	}

	// UpdateBot omitting credentials preserves encrypted secrets; providing Webhook updates mode cleanly.
	updated, err := store.UpdateBot(ctx, created.ID, UpdateBotInput{
		Name:      "家庭 TG 助手 v2",
		Transport: TransportWebhook,
	})
	if err != nil {
		t.Fatalf("UpdateBot failed: %v", err)
	}
	if updated.Name != "家庭 TG 助手 v2" || updated.WebhookPath != "/api/v1/im/webhook/"+created.ID {
		t.Fatalf("unexpected updated bot: %+v", updated)
	}
	rec, err := store.getBotRecord(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := store.decryptCredentials(rec.CredentialsEnc)
	if err != nil || creds.BotToken != rawToken || creds.WebhookSecret != rawWebhookSec {
		t.Fatalf("UpdateBot failed to preserve credentials: %+v err=%v", creds, err)
	}

	// Create a user & binding, then verify DeleteBot cascades im_user_bindings.
	authSvc := auth.NewService(database.DB, cfgMgr)
	u, err := authSvc.CreateUser(ctx, "alice", "StrongPass123!", auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpsertBinding(ctx, created.ID, PlatformTelegram, "tg-100", "tg-100", "Alice", u.ID); err != nil {
		t.Fatalf("UpsertBinding failed: %v", err)
	}
	bindings, err := store.ListBindingsByUser(ctx, u.ID)
	if err != nil || len(bindings) != 1 {
		t.Fatalf("expected 1 binding, got %+v err=%v", bindings, err)
	}

	if err := store.DeleteBot(ctx, created.ID); err != nil {
		t.Fatalf("DeleteBot failed: %v", err)
	}
	bindingsAfter, err := store.ListBindingsByUser(ctx, u.ID)
	if err != nil || len(bindingsAfter) != 0 {
		t.Fatalf("expected cascade delete of bindings, got %+v err=%v", bindingsAfter, err)
	}
}

func TestStoreBindCodeActionAndPromptShortcuts(t *testing.T) {
	_, database := setupBotTestDB(t)
	store := NewStore(database.DB, nil)

	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	store.WithClock(func() time.Time { return now })

	bc, err := store.CreateBindCode("usr_1")
	if err != nil {
		t.Fatalf("CreateBindCode failed: %v", err)
	}
	if len(bc.Code) != 6 || bc.ExpiresInSec != 300 {
		t.Fatalf("unexpected bind code: %+v", bc)
	}

	// Valid single-use consumption.
	uid, ok := store.ConsumeBindCode(bc.Code)
	if !ok || uid != "usr_1" {
		t.Fatalf("expected first ConsumeBindCode to succeed, got uid=%q ok=%v", uid, ok)
	}
	if _, ok := store.ConsumeBindCode(bc.Code); ok {
		t.Fatalf("expected second ConsumeBindCode to fail (single-use)")
	}

	// Expired bind code fails.
	bcExp, err := store.CreateBindCode("usr_2")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(6 * time.Minute)
	if _, ok := store.ConsumeBindCode(bcExp.Code); ok {
		t.Fatalf("expected expired bind code to fail")
	}

	// ActionStore compact callback tokens (must fit Telegram 64-byte callback_data limit).
	tok := store.PutAction(ActionPayload{
		Kind:        ActionSubscribe,
		OwnerUserID: "usr_1",
		Title:       "Dune",
	})
	if len(tok) > 32 {
		t.Fatalf("action token too long for Telegram callback_data: %d (%s)", len(tok), tok)
	}
	gotAct, ok := store.GetAction(tok)
	if !ok || gotAct.Title != "Dune" {
		t.Fatalf("GetAction failed: %+v ok=%v", gotAct, ok)
	}

	// Numeric prompt shortcut resolution.
	store.SetPromptActions("bot_1", "ext_1", []string{"tok-a", "tok-b"})
	if resolved, ok := store.ResolvePromptNumber("bot_1", "ext_1", 2); !ok || resolved != "tok-b" {
		t.Fatalf("ResolvePromptNumber failed: got=%q ok=%v", resolved, ok)
	}
	if _, ok := store.ResolvePromptNumber("bot_1", "ext_1", 3); ok {
		t.Fatalf("expected out-of-range prompt number to fail")
	}

	now = now.Add(25 * time.Hour)
	if _, ok := store.GetAction(tok); ok {
		t.Fatalf("expected action token expired after 24h")
	}
}

func TestManagerRejectsSSRFAPIBaseOnSave(t *testing.T) {
	ctx := context.Background()
	cfgMgr, database := setupBotTestDB(t)
	mgr := NewManager(Deps{DB: database.DB, Cfg: cfgMgr})

	if _, err := mgr.CreateBot(ctx, CreateBotInput{
		Name:      "SSRFBot",
		Platform:  PlatformTelegram,
		Transport: TransportWebhook,
		Credentials: BotCredentials{
			BotToken: "111:AAA",
			APIBase:  "http://169.254.169.254/latest",
		},
	}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked on CreateBot with metadata APIBase, got %v", err)
	}

	created, err := mgr.CreateBot(ctx, CreateBotInput{
		Name:        "CleanBot",
		Platform:    PlatformTelegram,
		Transport:   TransportWebhook,
		Credentials: BotCredentials{BotToken: "111:AAA"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.UpdateBot(ctx, created.ID, UpdateBotInput{
		Credentials: BotCredentials{APIBase: "http://127.0.0.1:9000"},
	}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked on UpdateBot with loopback APIBase, got %v", err)
	}
}
