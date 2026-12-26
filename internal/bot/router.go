package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"yijie/internal/auth"
	"yijie/internal/config"
	"yijie/internal/delivery"
	"yijie/internal/discover"
	"yijie/internal/kernel"
	"yijie/internal/pluginmgr"
	"yijie/sdk/pluginv2"
)

const (
	rateWindow     = time.Minute
	rateMaxBurst   = 15
	maxSearchItems = 5
	maxListItems   = 10
)

// DiscoverSearcher is satisfied by *discover.Service and mock searchers in tests.
type DiscoverSearcher interface {
	Search(ctx context.Context, scope discover.UserScope, q discover.SearchQuery) (*discover.SearchResponse, error)
}

// Deps supplies core yijie services reused by the private-chat bot router and manager.
type Deps struct {
	DB         *sql.DB
	Cfg        *config.Manager
	Auth       *auth.Service
	Discover   DiscoverSearcher
	WorkGraph  *kernel.WorkGraph
	Reconciler *kernel.Reconciler
	Plugins    *pluginmgr.Manager
	RateBudget *kernel.RateBudget
	EventBus   *kernel.EventBus
	Guard      *delivery.Guard
}

// CommandRouter handles private-chat commands, natural search queries, and interactive button actions.
type CommandRouter struct {
	store *Store
	deps  Deps

	rateMu sync.Mutex
	rates  map[string][]time.Time
}

// NewCommandRouter creates a CommandRouter wired to canonical yijie kernel services.
func NewCommandRouter(store *Store, deps Deps) *CommandRouter {
	return &CommandRouter{
		store: store,
		deps:  deps,
		rates: make(map[string][]time.Time),
	}
}

func (r *CommandRouter) allowUser(botID, extUserID string) bool {
	now := r.store.now()
	cutoff := now.Add(-rateWindow)
	key := promptKey(botID, extUserID)

	r.rateMu.Lock()
	defer r.rateMu.Unlock()
	prev := r.rates[key]
	filtered := prev[:0]
	for _, ts := range prev {
		if ts.After(cutoff) {
			filtered = append(filtered, ts)
		}
	}
	if len(filtered) >= rateMaxBurst {
		r.rates[key] = filtered
		return false
	}
	r.rates[key] = append(filtered, now)
	return true
}

// HandleIncoming processes one normalized private-chat event and returns an optional reply message.
func (r *CommandRouter) HandleIncoming(ctx context.Context, bot botRecord, ev IncomingEvent) *ReplyMessage {
	if strings.TrimSpace(ev.ExternalUserID) == "" {
		return nil
	}
	if !r.allowUser(bot.ID, ev.ExternalUserID) {
		return &ReplyMessage{
			Title:      "操作过于频繁",
			Body:       "请稍等片刻后再试。",
			CallbackID: ev.CallbackID,
		}
	}

	text := strings.TrimSpace(ev.Text)

	// Handle /start, /help, /bind before checking user binding.
	if ev.ActionToken == "" {
		cmd, arg := splitCommand(text)
		switch cmd {
		case "/start", "/help", "帮助":
			if !bot.Settings.InteractiveEnabled() {
				return &ReplyMessage{
					Title: "yijie 通知绑定",
					Body: strings.Join([]string{
						"当前渠道已开启事件推送，绑定后可接收个人权限内的入库通知：",
						"• /bind <绑定码> — 绑定网页端账号",
						"• /whoami — 查看当前绑定账号",
					}, "\n"),
				}
			}
			return &ReplyMessage{
				Title: "yijie 影音助手",
				Body: strings.Join([]string{
					"直接发送片名即可搜索并一键订阅，常用指令：",
					"• /bind <绑定码> — 绑定网页端账号",
					"• /whoami — 查看当前绑定账号",
					"• /sub <片名> — 搜索并订阅影视",
					"• /list — 查看待入库列表",
					"• /tasks — 查看入库执行进度",
					"• /confirm <编号> — 选择候选片源入库",
					"• /retry <编号> — 重试失败或待处理的入库项",
					"• /cancel <编号> — 取消并移除待入库",
					"• /lib <片名> — 查询片库已有片源",
					"• /status — 查看插件与服务状态（管理员）",
				}, "\n"),
			}
		case "/bind", "绑定":
			return r.handleBind(ctx, bot, ev, arg)
		}
	}

	// Require bound, active yijie user for all media & library actions.
	binding, err := r.store.FindBinding(ctx, bot.ID, ev.ExternalUserID)
	if err != nil {
		return &ReplyMessage{
			Title:      "尚未绑定账号",
			Body:       "请在 yijie 网页端右上角「账户菜单 → 机器人绑定」生成绑定码，然后发送：\n/bind <6位绑定码>",
			CallbackID: ev.CallbackID,
		}
	}

	user, err := r.loadActiveUser(ctx, binding.YijieUserID)
	if err != nil {
		return &ReplyMessage{
			Title:      "账号状态不可用",
			Body:       err.Error(),
			CallbackID: ev.CallbackID,
		}
	}

	if !bot.Settings.InteractiveEnabled() {
		if ev.ActionToken == "" {
			if cmd, _ := splitCommand(text); cmd == "/whoami" || cmd == "我是谁" {
				roleLabel := user.RoleName
				if roleLabel == "" {
					roleLabel = string(user.Role)
				}
				return &ReplyMessage{
					Title: "当前绑定账号",
					Body:  fmt.Sprintf("用户名：%s\n角色：%s", user.Username, roleLabel),
				}
			}
		}
		return &ReplyMessage{
			Title:      "未开启消息机器人",
			Body:       "当前渠道仅用于事件推送，如需对话搜片请在系统设置中开启消息机器人。",
			CallbackID: ev.CallbackID,
		}
	}

	if ev.ActionToken != "" {
		// Reject card callbacks originating outside the user's bound private chat (e.g. forwarded to a group).
		if binding.ExternalChatID != "" && ev.ExternalChatID != "" && ev.ExternalChatID != binding.ExternalChatID {
			return &ReplyMessage{
				Title:      "仅支持私聊操作",
				Body:       "请勿在群聊中转发或点击卡片按钮，请在机器人私聊窗口内操作。",
				CallbackID: ev.CallbackID,
			}
		}
		if ev.ExternalName != "" && ev.ExternalName != binding.ExternalName {
			_, _ = r.store.UpsertBinding(ctx, bot.ID, bot.Platform, ev.ExternalUserID, binding.ExternalChatID, ev.ExternalName, user.ID)
		}
		rep := r.handleActionToken(ctx, bot, *user, ev.ExternalUserID, ev.ActionToken, ev.MessageID)
		if rep != nil {
			rep.CallbackID = ev.CallbackID
		}
		return rep
	}

	// Update latest DM chat_id/name asynchronously if changed (private text commands only).
	if (ev.ExternalChatID != "" && ev.ExternalChatID != binding.ExternalChatID) ||
		(ev.ExternalName != "" && ev.ExternalName != binding.ExternalName) {
		_, _ = r.store.UpsertBinding(ctx, bot.ID, bot.Platform, ev.ExternalUserID, ev.ExternalChatID, ev.ExternalName, user.ID)
	}

	// Numeric shortcut (1..9) triggers the latest interactive prompt's N-th button.
	if n, err := strconv.Atoi(text); err == nil && n >= 1 && n <= 9 {
		if tok, ok := r.store.ResolvePromptNumber(bot.ID, ev.ExternalUserID, n); ok {
			return r.handleActionToken(ctx, bot, *user, ev.ExternalUserID, tok, "")
		}
	}

	cmd, arg := splitCommand(text)
	switch cmd {
	case "/whoami":
		roleLabel := user.RoleName
		if roleLabel == "" {
			roleLabel = string(user.Role)
		}
		return &ReplyMessage{
			Title: "当前绑定账号",
			Body:  fmt.Sprintf("用户名：%s\n角色：%s", user.Username, roleLabel),
		}
	case "/search", "/sub", "/subscribe", "订阅", "搜索":
		if strings.TrimSpace(arg) == "" {
			return &ReplyMessage{Title: "缺少片名", Body: "用法：/sub <片名> 或直接发送片名"}
		}
		return r.handleSearch(ctx, bot, *user, ev.ExternalUserID, arg)
	case "/list", "/intents", "待入库":
		return r.handleListIntents(ctx, bot, *user, ev.ExternalUserID, strings.EqualFold(strings.TrimSpace(arg), "all"))
	case "/tasks", "/acquisitions", "任务":
		return r.handleListTasks(ctx, *user)
	case "/confirm", "确认":
		return r.handleConfirmCmd(ctx, bot, *user, ev.ExternalUserID, arg)
	case "/retry", "重试":
		return r.handleRetryCmd(ctx, bot, *user, ev.ExternalUserID, arg)
	case "/cancel", "/del", "/delete", "取消", "删除":
		return r.handleCancelCmd(ctx, bot, *user, ev.ExternalUserID, arg)
	case "/lib", "/library", "片库":
		return r.handleLibrarySearch(ctx, *user, arg)
	case "/status", "状态":
		return r.handleSystemStatus(ctx, *user)
	default:
		if strings.HasPrefix(text, "/") {
			return &ReplyMessage{
				Title: "未知指令",
				Body:  "发送 /help 查看可用指令，或直接发送片名搜索订阅。",
			}
		}
		if text == "" {
			return nil
		}
		return r.handleSearch(ctx, bot, *user, ev.ExternalUserID, text)
	}
}

func (r *CommandRouter) handleBind(ctx context.Context, bot botRecord, ev IncomingEvent, rawCode string) *ReplyMessage {
	code := strings.TrimSpace(rawCode)
	if code == "" {
		return &ReplyMessage{
			Title: "用法：/bind <绑定码>",
			Body:  "请在 yijie 网页端右上角「账户菜单 → 机器人绑定」获取 6 位绑定码。",
		}
	}
	userID, ok := r.store.ConsumeBindCode(code)
	if !ok {
		return &ReplyMessage{
			Title: "绑定码无效或已过期",
			Body:  "请在 yijie 网页端重新生成 6 位绑定码。",
		}
	}
	user, err := r.loadActiveUser(ctx, userID)
	if err != nil {
		return &ReplyMessage{Title: "绑定失败", Body: err.Error()}
	}
	chatID := ev.ExternalChatID
	if chatID == "" {
		chatID = ev.ExternalUserID
	}
	if _, err := r.store.UpsertBinding(ctx, bot.ID, bot.Platform, ev.ExternalUserID, chatID, ev.ExternalName, user.ID); err != nil {
		return &ReplyMessage{Title: "保存绑定失败", Body: err.Error()}
	}
	return &ReplyMessage{
		Title: "绑定成功",
		Body:  fmt.Sprintf("已绑定 yijie 用户「%s」。现在可以直接发送片名搜索并一键订阅。", user.Username),
	}
}

func (r *CommandRouter) loadActiveUser(ctx context.Context, userID string) (*auth.User, error) {
	if r.deps.Auth == nil {
		return nil, errors.New("认证服务未初始化")
	}
	u, err := r.deps.Auth.GetUser(ctx, userID)
	if err != nil {
		return nil, errors.New("绑定的账号不存在，请重新绑定")
	}
	if u.Disabled {
		return nil, errors.New("账号已被禁用")
	}
	if exp, hasExp, pErr := auth.ParseExpiry(u.ExpiresAt); pErr == nil && hasExp && r.store.now().After(exp) {
		return nil, errors.New("账号已过期")
	}
	return u, nil
}

func (r *CommandRouter) handleSearch(ctx context.Context, bot botRecord, user auth.User, extUserID, rawQuery string) *ReplyMessage {
	if r.deps.Discover == nil {
		return &ReplyMessage{Title: "搜索不可用", Body: "发现搜索服务未初始化。"}
	}
	cleanQ, season, qualityHint := parseSearchHints(rawQuery)
	if cleanQ == "" {
		return &ReplyMessage{Title: "请输入片名", Body: "例如：沙丘 2 或 庆余年 第2季"}
	}

	resp, err := r.deps.Discover.Search(ctx, discover.UserScope{
		UserID:            user.ID,
		AllowAllLibraries: user.IsAdmin() || user.AllowAllLibraries,
		AllowedLibraryIDs: user.AllowedLibraryIDs,
	}, discover.SearchQuery{
		Q:         cleanQ,
		MediaType: "all",
		Page:      1,
		PageSize:  maxSearchItems,
	})
	if err != nil {
		return &ReplyMessage{Title: "搜索失败", Body: err.Error()}
	}
	if resp == nil || len(resp.Items) == 0 {
		return &ReplyMessage{Title: "未找到结果", Body: fmt.Sprintf("未找到与「%s」相关的影视作品。", cleanQ)}
	}

	items := resp.Items
	if len(items) > maxSearchItems {
		items = items[:maxSearchItems]
	}

	promptTokens := make([]string, 0, len(items))
	for _, item := range items {
		tok := r.store.PutAction(ActionPayload{
			Kind:          ActionSubscribe,
			OwnerUserID:   user.ID,
			Title:         item.Title,
			OriginalTitle: item.OriginalTitle,
			Year:          item.Year,
			MediaType:     item.MediaType,
			TMDBID:        item.TMDBID,
			DoubanID:      item.DoubanID,
			IMDBID:        item.IMDBID,
			BangumiID:     item.BangumiID,
			PosterURL:     item.PosterURL,
			Overview:      item.Overview,
			TargetSeason:  season,
			QualityHint:   qualityHint,
		})
		promptTokens = append(promptTokens, tok)
	}

	r.store.SetPromptActions(bot.ID, extUserID, promptTokens)

	sess := SearchSession{
		OwnerUserID: user.ID,
		Query:       cleanQ,
		Season:      season,
		QualityHint: qualityHint,
		Items:       append([]discover.DiscoverCard(nil), items...),
		SubTokens:   promptTokens,
	}
	sessID := r.store.PutSearchSession(sess)
	return r.buildSearchReply(sessID, sess, 0, "")
}

func (r *CommandRouter) buildSearchReply(sessID string, sess SearchSession, idx int, editMsgID string) *ReplyMessage {
	if len(sess.Items) == 0 || len(sess.SubTokens) != len(sess.Items) {
		return &ReplyMessage{Title: "搜索结果已失效", Body: "请重新发送片名搜索。"}
	}
	n := len(sess.Items)
	idx = ((idx % n) + n) % n
	cur := sess.Items[idx]

	mediaKindLabel := func(mt string) string {
		if mt == "tv" {
			return "剧集"
		}
		return "电影"
	}

	var bodyLines []string
	head := fmt.Sprintf("《%s》", cur.Title)
	if cur.Year > 0 {
		head += fmt.Sprintf(" (%d)", cur.Year)
	}
	if orig := strings.TrimSpace(cur.OriginalTitle); orig != "" && orig != strings.TrimSpace(cur.Title) {
		head += " / " + orig
	}
	if cur.InLibrary {
		head += " [已入库]"
	}
	bodyLines = append(bodyLines, head)

	var typeParts []string
	typeParts = append(typeParts, mediaKindLabel(cur.MediaType))
	if len(cur.Genres) > 0 {
		maxG := 3
		if len(cur.Genres) < maxG {
			maxG = len(cur.Genres)
		}
		typeParts = append(typeParts, strings.Join(cur.Genres[:maxG], " / "))
	}
	if cur.Rating > 0 {
		typeParts = append(typeParts, fmt.Sprintf("★%.1f", cur.Rating))
	}
	bodyLines = append(bodyLines, "类型："+strings.Join(typeParts, " · "))

	overview := cleanInlineText(cur.Overview)
	if overview == "" {
		overview = "暂无简介"
	} else {
		overview = truncateRunes(overview, 140)
	}
	bodyLines = append(bodyLines, "简介："+overview)

	if n > 1 {
		bodyLines = append(bodyLines, "", "全部结果：")
		for i, item := range sess.Items {
			yearStr := ""
			if item.Year > 0 {
				yearStr = fmt.Sprintf(" (%d)", item.Year)
			}
			genreSuffix := ""
			if len(item.Genres) > 0 {
				maxG := 2
				if len(item.Genres) < maxG {
					maxG = len(item.Genres)
				}
				genreSuffix = " · " + strings.Join(item.Genres[:maxG], "/")
			}
			ratingStr := ""
			if item.Rating > 0 {
				ratingStr = fmt.Sprintf(" ★%.1f", item.Rating)
			}
			libBadge := ""
			if item.InLibrary {
				libBadge = " [已入库]"
			}
			curMark := ""
			if i == idx {
				curMark = " ◀"
			}
			bodyLines = append(bodyLines, fmt.Sprintf("%d. 《%s》%s · %s%s%s%s%s", i+1, item.Title, yearStr, mediaKindLabel(item.MediaType), genreSuffix, ratingStr, libBadge, curMark))
		}
	}

	subLabel := fmt.Sprintf("订阅《%s》", truncateRunes(cur.Title, 14))
	if cur.InLibrary {
		subLabel = fmt.Sprintf("已入库 · %s", truncateRunes(cur.Title, 14))
	}
	buttons := [][]ActionButton{
		{{Label: subLabel, Token: sess.SubTokens[idx]}},
	}
	if n > 1 {
		prevIdx := (idx - 1 + n) % n
		nextIdx := (idx + 1) % n
		prevTok := r.store.PutAction(ActionPayload{
			Kind:            ActionSearchPage,
			OwnerUserID:     sess.OwnerUserID,
			SearchSessionID: sessID,
			SearchIndex:     prevIdx,
		})
		nextTok := r.store.PutAction(ActionPayload{
			Kind:            ActionSearchPage,
			OwnerUserID:     sess.OwnerUserID,
			SearchSessionID: sessID,
			SearchIndex:     nextIdx,
		})
		buttons = append(buttons, []ActionButton{
			{Label: "◀ 上一条", Token: prevTok},
			{Label: "下一条 ▶", Token: nextTok},
		})
	}

	title := fmt.Sprintf("搜索：%s", sess.Query)
	var titleHints []string
	if sess.Season > 0 {
		titleHints = append(titleHints, fmt.Sprintf("第 %d 季", sess.Season))
	}
	if sess.QualityHint != "" {
		titleHints = append(titleHints, sess.QualityHint)
	}
	if n > 1 {
		titleHints = append(titleHints, fmt.Sprintf("第 %d/%d 条", idx+1, n))
	}
	if len(titleHints) > 0 {
		title += "（" + strings.Join(titleHints, " · ") + "）"
	}

	hint := "回复数字 1 一键订阅"
	if n > 1 {
		hint = fmt.Sprintf("回复数字 1-%d 一键订阅", n)
	}

	return &ReplyMessage{
		Title:         title,
		Body:          strings.Join(bodyLines, "\n"),
		ImageURL:      resolvePosterURL(cur.PosterURL, r.deps.Cfg),
		Buttons:       buttons,
		NumberedHint:  hint,
		EditMessageID: editMsgID,
	}
}

func cleanInlineText(s string) string {
	fields := strings.Fields(strings.TrimSpace(s))
	return strings.Join(fields, " ")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max]) + "…"
}

func (r *CommandRouter) handleActionToken(ctx context.Context, bot botRecord, user auth.User, extUserID, tok, messageID string) *ReplyMessage {
	act, ok := r.store.GetAction(tok)
	if !ok {
		return &ReplyMessage{
			Title: "操作已过期",
			Body:  "请重新搜索或发送 /list 查看待入库队列。",
		}
	}
	if act.OwnerUserID != "" && act.OwnerUserID != user.ID && !canUserManageAllIntents(user) {
		return &ReplyMessage{
			Title: "无权操作",
			Body:  "该操作属于其他家庭成员。",
		}
	}
	// Write-type actions are consumed atomically after ownership check so a captured
	// action token cannot be replayed (R-G03); read-only paging/prompt actions stay reusable.
	if actionIsWrite(act.Kind) {
		consumed, cOk := r.store.ConsumeAction(tok)
		if !cOk {
			return &ReplyMessage{
				Title: "操作已过期",
				Body:  "请重新搜索或发送 /list 查看待入库队列。",
			}
		}
		act = consumed
	}

	switch act.Kind {
	case ActionSubscribe:
		return r.executeSubscribe(ctx, bot, user, extUserID, act)
	case ActionSearchPage:
		sess, sOk := r.store.GetSearchSession(act.SearchSessionID)
		if !sOk {
			return &ReplyMessage{
				Title: "搜索结果已过期",
				Body:  "请重新发送片名搜索。",
			}
		}
		return r.buildSearchReply(act.SearchSessionID, sess, act.SearchIndex, messageID)
	case ActionConfirmCandidate:
		return r.executeConfirmCandidate(ctx, bot.ID, user, act.IntentID, act.CandidateID)
	case ActionSelectIntent:
		return r.renderCandidatePrompt(ctx, bot, user, extUserID, act.IntentID)
	case ActionRetryIntent:
		return r.executeRetryIntent(ctx, bot, user, extUserID, act.IntentID)
	case ActionDeleteIntent:
		return r.executeDeleteIntent(ctx, user, act.IntentID)
	default:
		return &ReplyMessage{Title: "不支持的操作", Body: "请重新搜索或查看 /list。"}
	}
}

func (r *CommandRouter) executeSubscribe(ctx context.Context, bot botRecord, user auth.User, extUserID string, act ActionPayload) *ReplyMessage {
	if r.deps.WorkGraph == nil || r.deps.Reconciler == nil {
		return &ReplyMessage{Title: "订阅失败", Body: "待入库服务未启用。"}
	}
	workKind := kernel.WorkKindMovie
	intentType := kernel.IntentWant
	if strings.EqualFold(act.MediaType, "tv") || strings.EqualFold(act.MediaType, "series") {
		workKind = kernel.WorkKindSeries
		intentType = kernel.IntentSubscribe
	}
	meta := map[string]any{}
	if act.PosterURL != "" {
		meta["poster_url"] = act.PosterURL
	}
	if act.Overview != "" {
		meta["overview"] = act.Overview
	}

	work, err := r.deps.WorkGraph.UpsertWork(ctx, kernel.UpsertWorkInput{
		Kind:          workKind,
		Title:         act.Title,
		OriginalTitle: act.OriginalTitle,
		Year:          act.Year,
		CanonicalKeys: kernel.CanonicalKeys{
			TMDB:    act.TMDBID,
			Douban:  act.DoubanID,
			IMDB:    act.IMDBID,
			Bangumi: act.BangumiID,
		},
		Metadata: meta,
	})
	if err != nil {
		return &ReplyMessage{Title: "订阅失败", Body: err.Error()}
	}

	targetLibID := strings.TrimSpace(bot.Settings.DefaultTargetLibraryID)
	if targetLibID == "" {
		targetLibID = r.pickDefaultLibraryForKind(ctx, workKind)
	}
	autonomy := kernel.AutonomyAuto
	if strings.EqualFold(bot.Settings.DefaultAutonomyMode, string(kernel.AutonomyManual)) {
		autonomy = kernel.AutonomyManual
	}
	profileID := bot.Settings.DefaultQualityProfileID
	if act.QualityHint != "" {
		if matched := matchQualityProfileByHint(ctx, r.deps.DB, act.QualityHint); matched != "" {
			profileID = matched
		}
	}

	intent, err := r.deps.Reconciler.CreateIntent(ctx, kernel.CreateIntentInput{
		UserID:           user.ID,
		WorkID:           work.ID,
		IntentType:       intentType,
		AutonomyMode:     autonomy,
		QualityProfileID: profileID,
		TargetProviderID: bot.Settings.DefaultTargetProviderID,
		TargetLibraryID:  targetLibID,
		TargetSeason:     act.TargetSeason,
	})
	if err != nil {
		return &ReplyMessage{Title: "创建待入库失败", Body: err.Error()}
	}

	r.store.SuppressIntentPush(bot.ID, intent.ID)
	res, recErr := r.deps.Reconciler.ReconcileIntent(ctx, intent.ID)
	if res != nil && res.Intent != nil {
		intent = res.Intent
	} else if refreshed, gErr := r.deps.Reconciler.GetIntent(ctx, intent.ID); gErr == nil {
		intent = refreshed
	}

	if intent.State == kernel.IntentStateAwaitingConfirm && len(intent.Candidates) > 0 {
		return r.BuildConfirmReply(bot.ID, extUserID, work.Title, *intent)
	}

	switch intent.State {
	case kernel.IntentStateFulfilled:
		return &ReplyMessage{
			Title: fmt.Sprintf("《%s》已在片库中", work.Title),
			Body:  "片源已就绪，可直接前往 yijie 观影。",
		}
	case kernel.IntentStateAcquiring:
		return &ReplyMessage{
			Title: fmt.Sprintf("已开始入库《%s》", work.Title),
			Body:  "已提交插件执行转存/下载，完成后将通知您。",
		}
	case kernel.IntentStateFailed:
		reason := intent.LastReason
		if reason == "" && recErr != nil {
			reason = recErr.Error()
		}
		tok := r.store.PutAction(ActionPayload{Kind: ActionRetryIntent, OwnerUserID: user.ID, IntentID: intent.ID})
		r.store.SetPromptActions(bot.ID, extUserID, []string{tok})
		return &ReplyMessage{
			Title:        fmt.Sprintf("已加入待入库：《%s》", work.Title),
			Body:         fmt.Sprintf("自动匹配未命中或失败：%s", emptyFallback(reason, "暂无可用候选资源")),
			Buttons:      [][]ActionButton{{{Label: "重试匹配", Token: tok}}},
			NumberedHint: "回复 1 重试匹配，或发送 /list 管理",
		}
	default:
		reason := intent.LastReason
		if reason == "" && recErr != nil {
			reason = recErr.Error()
		}
		return &ReplyMessage{
			Title: fmt.Sprintf("已加入待入库：《%s》", work.Title),
			Body:  emptyFallback(reason, "已进入自动追更队列，调谐器将持续匹配资源。"),
		}
	}
}

// BuildConfirmReply builds an interactive candidate-selection card for awaiting_confirm intents.
func (r *CommandRouter) BuildConfirmReply(botID, extUserID, workTitle string, intent kernel.WorkIntent) *ReplyMessage {
	if workTitle == "" {
		workTitle = r.lookupWorkTitle(context.Background(), intent.WorkID)
	}
	cands := intent.Candidates
	if len(cands) > maxSearchItems {
		cands = cands[:maxSearchItems]
	}

	var lines []string
	if intent.LastReason != "" {
		lines = append(lines, "原因："+intent.LastReason)
	}
	var buttons [][]ActionButton
	var row []ActionButton
	var tokens []string

	for i, sc := range cands {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, formatCandidateLine(sc)))
		tok := r.store.PutAction(ActionPayload{
			Kind:        ActionConfirmCandidate,
			OwnerUserID: intent.UserID,
			IntentID:    intent.ID,
			CandidateID: sc.Candidate.CandidateID,
		})
		tokens = append(tokens, tok)
		row = append(row, ActionButton{
			Label: fmt.Sprintf("选第 %d 项", i+1),
			Token: tok,
		})
		if len(row) == 2 || i == len(cands)-1 {
			buttons = append(buttons, row)
			row = nil
		}
	}

	if botID != "" && extUserID != "" {
		r.store.SetPromptActions(botID, extUserID, tokens)
	}

	return &ReplyMessage{
		Title:        fmt.Sprintf("请确认入库片源：《%s》", workTitle),
		Body:         strings.Join(lines, "\n"),
		Buttons:      buttons,
		NumberedHint: fmt.Sprintf("点击按钮或回复数字 1-%d 确认入库", len(cands)),
	}
}

func (r *CommandRouter) executeConfirmCandidate(ctx context.Context, botID string, user auth.User, intentID, candidateID string) *ReplyMessage {
	if r.deps.Reconciler == nil {
		return &ReplyMessage{Title: "确认失败", Body: "待入库服务未启用。"}
	}
	intent, err := r.deps.Reconciler.GetIntent(ctx, intentID)
	if err != nil {
		return &ReplyMessage{Title: "确认失败", Body: "未找到对应的待入库记录。"}
	}
	if !canUserManageAllIntents(user) && intent.UserID != user.ID {
		return &ReplyMessage{Title: "无权操作", Body: "仅可确认自己的待入库记录。"}
	}
	r.store.SuppressIntentPush(botID, intentID)
	task, err := r.deps.Reconciler.ConfirmCandidate(ctx, intentID, candidateID)
	if err != nil {
		return &ReplyMessage{Title: "确认入库失败", Body: err.Error()}
	}
	title := r.lookupWorkTitle(ctx, intent.WorkID)
	if task != nil && task.State == kernel.AcqStateCompleted {
		return &ReplyMessage{
			Title: fmt.Sprintf("《%s》已入库完成", title),
			Body:  "片源已自动挂载，可直接播放。",
		}
	}
	return &ReplyMessage{
		Title: fmt.Sprintf("已确认入库：《%s》", title),
		Body:  fmt.Sprintf("已提交插件执行转存/下载（任务 %s），完成后将通知您。", task.ID),
	}
}

func (r *CommandRouter) handleListIntents(ctx context.Context, bot botRecord, user auth.User, extUserID string, showAll bool) *ReplyMessage {
	if r.deps.Reconciler == nil {
		return &ReplyMessage{Title: "待入库不可用", Body: "待入库服务未启用。"}
	}
	filter := kernel.ListIntentsFilter{Limit: maxListItems}
	if !showAll || !canUserManageAllIntents(user) {
		filter.UserID = user.ID
	}
	intents, err := r.deps.Reconciler.ListIntents(ctx, filter)
	if err != nil {
		return &ReplyMessage{Title: "查询失败", Body: err.Error()}
	}
	if len(intents) == 0 {
		return &ReplyMessage{Title: "待入库为空", Body: "当前没有待入库或追更记录。直接发送片名即可订阅。"}
	}

	var lines []string
	var intentIDs []string
	var buttons [][]ActionButton
	var row []ActionButton
	var promptTokens []string

	for i, it := range intents {
		workTitle := r.lookupWorkTitle(ctx, it.WorkID)
		seasonTag := ""
		if it.TargetSeason > 0 {
			seasonTag = fmt.Sprintf(" 第%d季", it.TargetSeason)
		}
		line := fmt.Sprintf("%d. 《%s》%s · %s", i+1, workTitle, seasonTag, intentStateLabel(it.State))
		if it.LastReason != "" && it.State != kernel.IntentStateFulfilled {
			line += "（" + it.LastReason + "）"
		}
		lines = append(lines, line)
		intentIDs = append(intentIDs, it.ID)

		if len(promptTokens) < maxSearchItems {
			switch it.State {
			case kernel.IntentStateAwaitingConfirm:
				tok := r.store.PutAction(ActionPayload{Kind: ActionSelectIntent, OwnerUserID: it.UserID, IntentID: it.ID})
				promptTokens = append(promptTokens, tok)
				row = append(row, ActionButton{Label: fmt.Sprintf("选源 #%d", i+1), Token: tok})
			case kernel.IntentStateFailed, kernel.IntentStateWanted:
				tok := r.store.PutAction(ActionPayload{Kind: ActionRetryIntent, OwnerUserID: it.UserID, IntentID: it.ID})
				promptTokens = append(promptTokens, tok)
				row = append(row, ActionButton{Label: fmt.Sprintf("重试 #%d", i+1), Token: tok})
			}
			if len(row) == 2 {
				buttons = append(buttons, row)
				row = nil
			}
		}
	}
	if len(row) > 0 {
		buttons = append(buttons, row)
	}

	r.store.SetIntentList(bot.ID, extUserID, intentIDs)
	r.store.SetPromptActions(bot.ID, extUserID, promptTokens)

	return &ReplyMessage{
		Title:        "待入库列表",
		Body:         strings.Join(lines, "\n"),
		Buttons:      buttons,
		NumberedHint: "可用 /confirm <编号> 选源、/retry <编号> 重试、/cancel <编号> 取消",
	}
}

func (r *CommandRouter) handleListTasks(ctx context.Context, user auth.User) *ReplyMessage {
	if r.deps.Reconciler == nil {
		return &ReplyMessage{Title: "任务不可用", Body: "待入库服务未启用。"}
	}
	tasks, err := r.deps.Reconciler.ListAcquisitionTasks(ctx, "")
	if err != nil {
		return &ReplyMessage{Title: "查询失败", Body: err.Error()}
	}

	allowAll := canUserManageAllIntents(user)
	var lines []string
	for _, t := range tasks {
		if !allowAll {
			intent, gErr := r.deps.Reconciler.GetIntent(ctx, t.IntentID)
			if gErr != nil || intent.UserID != user.ID {
				continue
			}
		}
		workTitle := r.lookupWorkTitle(ctx, t.WorkID)
		line := fmt.Sprintf("• 《%s》· %s (%d%%)", workTitle, acqStateLabel(t.State), t.ProgressPct)
		if t.ErrorDetail != "" {
			line += " — " + t.ErrorDetail
		}
		lines = append(lines, line)
		if len(lines) >= maxListItems {
			break
		}
	}
	if len(lines) == 0 {
		return &ReplyMessage{Title: "暂无入库任务", Body: "当前没有进行中或最近的转存/下载任务。"}
	}
	return &ReplyMessage{
		Title: "入库任务进度",
		Body:  strings.Join(lines, "\n"),
	}
}

func (r *CommandRouter) handleConfirmCmd(ctx context.Context, bot botRecord, user auth.User, extUserID, arg string) *ReplyMessage {
	if r.deps.Reconciler == nil {
		return &ReplyMessage{Title: "不可用", Body: "待入库服务未启用。"}
	}
	intentID := r.resolveIntentArg(ctx, bot.ID, extUserID, user, arg, kernel.IntentStateAwaitingConfirm)
	if intentID == "" {
		return &ReplyMessage{Title: "无待确认条目", Body: "当前没有等待选源确认的记录，请先发送 /list 查看编号。"}
	}
	return r.renderCandidatePrompt(ctx, bot, user, extUserID, intentID)
}

func (r *CommandRouter) renderCandidatePrompt(ctx context.Context, bot botRecord, user auth.User, extUserID, intentID string) *ReplyMessage {
	intent, err := r.deps.Reconciler.GetIntent(ctx, intentID)
	if err != nil {
		return &ReplyMessage{Title: "待入库记录不存在", Body: "请发送 /list 刷新列表。"}
	}
	if !canUserManageAllIntents(user) && intent.UserID != user.ID {
		return &ReplyMessage{Title: "无权操作", Body: "仅可操作自己的待入库记录。"}
	}
	if len(intent.Candidates) == 0 {
		return &ReplyMessage{Title: "暂无候选资源", Body: "该记录暂无可选候选，可发送 /retry 重试解析。"}
	}
	return r.BuildConfirmReply(bot.ID, extUserID, r.lookupWorkTitle(ctx, intent.WorkID), *intent)
}

func (r *CommandRouter) handleRetryCmd(ctx context.Context, bot botRecord, user auth.User, extUserID, arg string) *ReplyMessage {
	intentID := r.resolveIntentArg(ctx, bot.ID, extUserID, user, arg, "")
	if intentID == "" {
		return &ReplyMessage{Title: "请指定编号", Body: "先发送 /list 获取编号，再发送 /retry <编号>。"}
	}
	return r.executeRetryIntent(ctx, bot, user, extUserID, intentID)
}

func (r *CommandRouter) executeRetryIntent(ctx context.Context, bot botRecord, user auth.User, extUserID, intentID string) *ReplyMessage {
	if r.deps.Reconciler == nil {
		return &ReplyMessage{Title: "不可用", Body: "待入库服务未启用。"}
	}
	intent, err := r.deps.Reconciler.GetIntent(ctx, intentID)
	if err != nil {
		return &ReplyMessage{Title: "待入库记录不存在", Body: "请发送 /list 刷新列表。"}
	}
	if !canUserManageAllIntents(user) && intent.UserID != user.ID {
		return &ReplyMessage{Title: "无权操作", Body: "仅可重试自己的待入库记录。"}
	}
	r.store.SuppressIntentPush(bot.ID, intentID)
	res, err := r.deps.Reconciler.ReconcileIntent(ctx, intentID)
	if res != nil && res.Intent != nil {
		intent = res.Intent
	} else if cur, gErr := r.deps.Reconciler.GetIntent(ctx, intentID); gErr == nil {
		intent = cur
	}
	workTitle := r.lookupWorkTitle(ctx, intent.WorkID)
	if intent.State == kernel.IntentStateAwaitingConfirm && len(intent.Candidates) > 0 {
		return r.BuildConfirmReply(bot.ID, extUserID, workTitle, *intent)
	}
	if err != nil {
		return &ReplyMessage{
			Title: fmt.Sprintf("重试未成功：《%s》", workTitle),
			Body:  err.Error(),
		}
	}
	return &ReplyMessage{
		Title: fmt.Sprintf("《%s》状态：%s", workTitle, intentStateLabel(intent.State)),
		Body:  emptyFallback(intent.LastReason, "已完成新一轮匹配调谐。"),
	}
}

func (r *CommandRouter) handleCancelCmd(ctx context.Context, bot botRecord, user auth.User, extUserID, arg string) *ReplyMessage {
	intentID := r.resolveIntentArg(ctx, bot.ID, extUserID, user, arg, "")
	if intentID == "" {
		return &ReplyMessage{Title: "请指定编号", Body: "先发送 /list 获取编号，再发送 /cancel <编号>。"}
	}
	return r.executeDeleteIntent(ctx, user, intentID)
}

func (r *CommandRouter) executeDeleteIntent(ctx context.Context, user auth.User, intentID string) *ReplyMessage {
	if r.deps.Reconciler == nil || r.deps.DB == nil {
		return &ReplyMessage{Title: "不可用", Body: "待入库服务未初始化。"}
	}
	intent, err := r.deps.Reconciler.GetIntent(ctx, intentID)
	if err != nil {
		return &ReplyMessage{Title: "记录不存在", Body: "该待入库记录已不存在。"}
	}
	if !canUserManageAllIntents(user) && intent.UserID != user.ID {
		return &ReplyMessage{Title: "无权操作", Body: "仅可取消自己的待入库记录。"}
	}

	// Best-effort cancel any active plugin transfer task tied to this intent.
	if r.deps.Plugins != nil {
		tasks, _ := r.deps.Reconciler.ListAcquisitionTasks(ctx, intentID)
		for _, t := range tasks {
			if (t.State == kernel.AcqStatePending || t.State == kernel.AcqStateRunning) && t.TransferPluginID != "" && t.ExternalTaskID != "" {
				_, _ = r.deps.Plugins.CancelTransfer(ctx, t.TransferPluginID, pluginv2.CancelTransferRequest{
					TransferID: t.ExternalTaskID,
				})
			}
		}
	}

	if _, err := r.deps.DB.ExecContext(ctx, `DELETE FROM work_intents WHERE id = ?`, intentID); err != nil {
		return &ReplyMessage{Title: "取消失败", Body: err.Error()}
	}
	return &ReplyMessage{
		Title: fmt.Sprintf("已取消待入库：《%s》", r.lookupWorkTitle(ctx, intent.WorkID)),
		Body:  "已从待入库队列移除。",
	}
}

func (r *CommandRouter) handleLibrarySearch(ctx context.Context, user auth.User, rawQ string) *ReplyMessage {
	if r.deps.DB == nil || r.deps.WorkGraph == nil {
		return &ReplyMessage{Title: "不可用", Body: "片库服务未初始化。"}
	}
	q := strings.TrimSpace(rawQ)
	if q == "" {
		return &ReplyMessage{Title: "用法：/lib <片名>", Body: "输入片名关键词查询个人可访问片库。"}
	}

	rows, err := r.deps.DB.QueryContext(ctx, `
		SELECT DISTINCT w.id, w.title, w.year, w.kind, i.library_id
		FROM media_items i
		JOIN media_works w ON w.id = i.work_id
		WHERE i.missing = 0 AND w.kind IN ('movie', 'series')
		  AND (w.title LIKE ? OR w.original_title LIKE ?)
		ORDER BY w.updated_at DESC
		LIMIT 20
	`, "%"+q+"%", "%"+q+"%")
	if err != nil {
		return &ReplyMessage{Title: "查询失败", Body: err.Error()}
	}
	defer rows.Close()

	var lines []string
	seen := make(map[string]bool)
	for rows.Next() {
		var wid, title, kind, libID string
		var year int
		if err := rows.Scan(&wid, &title, &year, &kind, &libID); err != nil {
			continue
		}
		if !user.CanAccessLibrary(libID) || seen[wid] {
			continue
		}
		seen[wid] = true

		sources, _ := r.deps.WorkGraph.ListSources(ctx, wid, false)
		resTag := fmt.Sprintf("%d 个片源", len(sources))
		if len(sources) > 0 && sources[0].TechProfile.Resolution != "" {
			resTag = fmt.Sprintf("%s · %d 个片源", strings.ToUpper(sources[0].TechProfile.Resolution), len(sources))
		}
		yearStr := ""
		if year > 0 {
			yearStr = fmt.Sprintf(" (%d)", year)
		}
		lines = append(lines, fmt.Sprintf("%d. 《%s》%s · %s", len(lines)+1, title, yearStr, resTag))
		if len(lines) >= maxSearchItems {
			break
		}
	}
	if len(lines) == 0 {
		return &ReplyMessage{Title: "片库未命中", Body: fmt.Sprintf("可访问片库中未找到「%s」。直接发送片名可搜索并订阅。", q)}
	}
	return &ReplyMessage{
		Title: "片库查询：" + q,
		Body:  strings.Join(lines, "\n"),
	}
}

func (r *CommandRouter) handleSystemStatus(ctx context.Context, user auth.User) *ReplyMessage {
	if !user.IsAdmin() && !user.HasPermission(auth.PermAdminAccess) {
		return &ReplyMessage{Title: "权限不足", Body: "仅管理员可查看系统与插件运行状态。"}
	}

	var lines []string
	if r.deps.Plugins != nil {
		list, err := r.deps.Plugins.ListPlugins(ctx)
		if err == nil {
			running := 0
			var pluginDetails []string
			for _, p := range list {
				if p.Status == "running" {
					running++
				}
				pluginDetails = append(pluginDetails, fmt.Sprintf("  - %s (%s): %s", p.Name, strings.Join(p.Capabilities, "/"), p.Status))
			}
			lines = append(lines, fmt.Sprintf("v2 插件：%d/%d 运行中", running, len(list)))
			lines = append(lines, pluginDetails...)
		}
	}
	if r.deps.Reconciler != nil {
		awaiting, _ := r.deps.Reconciler.ListIntents(ctx, kernel.ListIntentsFilter{State: kernel.IntentStateAwaitingConfirm, Limit: 50})
		acquiring, _ := r.deps.Reconciler.ListIntents(ctx, kernel.ListIntentsFilter{State: kernel.IntentStateAcquiring, Limit: 50})
		lines = append(lines, fmt.Sprintf("待人工确认：%d · 正在入库：%d", len(awaiting), len(acquiring)))
	}
	if r.deps.RateBudget != nil {
		for _, b := range r.deps.RateBudget.ListProviderStatuses() {
			if b.InBackoff {
				lines = append(lines, fmt.Sprintf("风控退避中：%s（退避至 %s）", b.ProviderID, b.BackoffUntil))
			}
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "系统运行正常")
	}
	return &ReplyMessage{
		Title: "yijie 运行状态",
		Body:  strings.Join(lines, "\n"),
	}
}

func (r *CommandRouter) resolveIntentArg(ctx context.Context, botID, extUserID string, user auth.User, arg string, fallbackState kernel.IntentState) string {
	trimmed := strings.TrimSpace(arg)
	if trimmed != "" {
		if n, err := strconv.Atoi(trimmed); err == nil && n > 0 {
			if id, ok := r.store.ResolveIntentNumber(botID, extUserID, n); ok {
				return id
			}
		}
		if strings.HasPrefix(trimmed, "int_") {
			return trimmed
		}
	}
	if fallbackState != "" && r.deps.Reconciler != nil {
		f := kernel.ListIntentsFilter{State: fallbackState, Limit: 1}
		if !canUserManageAllIntents(user) {
			f.UserID = user.ID
		}
		list, err := r.deps.Reconciler.ListIntents(ctx, f)
		if err == nil && len(list) > 0 {
			return list[0].ID
		}
	}
	return ""
}

func (r *CommandRouter) lookupWorkTitle(ctx context.Context, workID string) string {
	if workID == "" || r.deps.DB == nil {
		return workID
	}
	var title string
	if err := r.deps.DB.QueryRowContext(ctx, `SELECT title FROM media_works WHERE id = ?`, workID).Scan(&title); err == nil && title != "" {
		return title
	}
	return workID
}

func (r *CommandRouter) pickDefaultLibraryForKind(ctx context.Context, kind kernel.WorkKind) string {
	if r.deps.DB == nil {
		return ""
	}
	wantType := "movie"
	if kind == kernel.WorkKindSeries || kind == kernel.WorkKindSeason || kind == kernel.WorkKindEpisode {
		wantType = "series"
	}
	var libID string
	if err := r.deps.DB.QueryRowContext(ctx, `SELECT id FROM libraries WHERE type = ? ORDER BY created_at ASC LIMIT 1`, wantType).Scan(&libID); err == nil && libID != "" {
		return libID
	}
	_ = r.deps.DB.QueryRowContext(ctx, `SELECT id FROM libraries ORDER BY created_at ASC LIMIT 1`).Scan(&libID)
	return libID
}

func canUserManageAllIntents(u auth.User) bool {
	return u.IsAdmin() || u.HasPermission(auth.PermAdminOrganize)
}

func splitCommand(text string) (string, string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", ""
	}
	fields := strings.Fields(trimmed)
	cmd := fields[0]
	// Strip optional @botname suffix from Telegram slash commands (e.g. /list@yijie_bot).
	if strings.HasPrefix(cmd, "/") {
		if idx := strings.IndexByte(cmd, '@'); idx > 0 {
			cmd = cmd[:idx]
		}
		cmd = strings.ToLower(cmd)
	}
	arg := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	return cmd, arg
}

var (
	seasonCNRe    = regexp.MustCompile(`第\s*(\d{1,2})\s*季`)
	seasonENRe    = regexp.MustCompile(`(?i)\bS0?(\d{1,2})\b`)
	qualityHintRe = regexp.MustCompile(`(?i)(?:^|\s)(4k|2160p|1080p|720p|480p|hdr|dv|杜比视界)(?:$|\s)`)
)

func parseSearchHints(raw string) (string, int, string) {
	s := strings.TrimSpace(raw)
	season := 0
	if m := seasonCNRe.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			season = n
			s = strings.TrimSpace(seasonCNRe.ReplaceAllString(s, " "))
		}
	} else if m := seasonENRe.FindStringSubmatch(s); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			season = n
			s = strings.TrimSpace(seasonENRe.ReplaceAllString(s, " "))
		}
	}

	qualityHint := ""
	if m := qualityHintRe.FindStringSubmatch(" " + s + " "); len(m) == 2 {
		tok := strings.ToUpper(strings.TrimSpace(m[1]))
		switch tok {
		case "4K", "2160P":
			qualityHint = "4K"
		case "DV", "杜比视界":
			qualityHint = "DV"
		default:
			qualityHint = tok
		}
		s = strings.TrimSpace(qualityHintRe.ReplaceAllString(" "+s+" ", " "))
	}

	s = strings.Join(strings.Fields(s), " ")
	return s, season, qualityHint
}

func matchQualityProfileByHint(ctx context.Context, db *sql.DB, hint string) string {
	if db == nil || strings.TrimSpace(hint) == "" {
		return ""
	}
	profiles, err := kernel.ListQualityProfiles(ctx, db)
	if err != nil || len(profiles) == 0 {
		return ""
	}
	upper := strings.ToUpper(strings.TrimSpace(hint))
	wantRes := ""
	wantHDR := false
	switch upper {
	case "4K", "2160P":
		wantRes = "2160p"
	case "1080P":
		wantRes = "1080p"
	case "720P":
		wantRes = "720p"
	case "480P":
		wantRes = "480p"
	case "HDR", "DV", "杜比视界":
		wantHDR = true
	}

	// Pass 1: exact match on preferred_resolutions[0] or require_hdr / prefer_hdr.
	for _, p := range profiles {
		if wantRes != "" && len(p.Rules.PreferredResolutions) > 0 && strings.EqualFold(p.Rules.PreferredResolutions[0], wantRes) {
			return p.ID
		}
		if wantHDR && (p.Rules.RequireHDR || p.Rules.PreferHDR) {
			return p.ID
		}
	}
	// Pass 2: name or id substring match.
	for _, p := range profiles {
		if strings.Contains(strings.ToUpper(p.Name), upper) || strings.Contains(strings.ToUpper(p.ID), upper) {
			return p.ID
		}
	}
	return ""
}

func formatCandidateLine(sc kernel.ScoredCandidate) string {
	c := sc.Candidate
	var tags []string
	if c.Resolution != "" {
		tags = append(tags, c.Resolution)
	}
	if c.Codec != "" {
		tags = append(tags, strings.ToUpper(c.Codec))
	}
	if c.HDR != "" && !strings.EqualFold(c.HDR, "sdr") {
		tags = append(tags, strings.ToUpper(c.HDR))
	}
	if c.SizeBytes > 0 {
		tags = append(tags, fmt.Sprintf("%.1fGB", float64(c.SizeBytes)/(1024*1024*1024)))
	}
	line := c.Title
	if len(tags) > 0 {
		line += " [" + strings.Join(tags, " · ") + "]"
	}
	return line
}

func intentStateLabel(s kernel.IntentState) string {
	switch s {
	case kernel.IntentStateWanted:
		return "待匹配"
	case kernel.IntentStateResolving:
		return "匹配中"
	case kernel.IntentStateAwaitingConfirm:
		return "待确认选源"
	case kernel.IntentStateAcquiring:
		return "入库中"
	case kernel.IntentStateFulfilled:
		return "已入库"
	case kernel.IntentStateFailed:
		return "失败"
	default:
		return string(s)
	}
}

func acqStateLabel(s kernel.AcquisitionState) string {
	switch s {
	case kernel.AcqStatePending:
		return "排队中"
	case kernel.AcqStateRunning:
		return "执行中"
	case kernel.AcqStateCompleted:
		return "已完成"
	case kernel.AcqStateFailed:
		return "失败"
	case kernel.AcqStateCancelled:
		return "已取消"
	default:
		return string(s)
	}
}

func emptyFallback(s, fb string) string {
	if strings.TrimSpace(s) == "" {
		return fb
	}
	return s
}
