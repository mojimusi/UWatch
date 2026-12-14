package tgbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mojimusi/UWatch/internal/addrutil"
	"github.com/mojimusi/UWatch/internal/chain"
	"github.com/mojimusi/UWatch/internal/config"
	"github.com/mojimusi/UWatch/internal/model"
	"github.com/mojimusi/UWatch/internal/service"
	"github.com/mojimusi/UWatch/internal/store"
)

// Bot 实现纯标准库 HTTP Long-Polling Telegram 机器人（零重型 SDK 依赖）。
// 同时实现 service.EventNotifier 与 chain.RateLimitAlertFunc。
type Bot struct {
	cfg           *config.Config
	store         *store.Store
	orderSvc      *service.OrderService
	chainMgr      *chain.Manager
	webhookWorker *service.WebhookWorker
	httpClient    *http.Client
	logger        *slog.Logger

	adminSet map[int64]struct{}

	alertMu      sync.Mutex
	lastAlertMap map[string]time.Time
}

// NewBot 构造 Telegram 管理与告警 Bot。
func NewBot(
	cfg *config.Config,
	st *store.Store,
	orderSvc *service.OrderService,
	chainMgr *chain.Manager,
	webhookWorker *service.WebhookWorker,
	httpClient *http.Client,
	logger *slog.Logger,
) *Bot {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 35 * time.Second}
	}
	if logger == nil {
		logger = slog.Default()
	}
	adminSet := make(map[int64]struct{}, len(cfg.Telegram.AdminChatIDs))
	for _, id := range cfg.Telegram.AdminChatIDs {
		adminSet[id] = struct{}{}
	}
	return &Bot{
		cfg:           cfg,
		store:         st,
		orderSvc:      orderSvc,
		chainMgr:      chainMgr,
		webhookWorker: webhookWorker,
		httpClient:    httpClient,
		logger:        logger,
		adminSet:      adminSet,
		lastAlertMap:  make(map[string]time.Time),
	}
}

// Enabled 判断 TG Bot 是否已配置启用。
func (b *Bot) Enabled() bool {
	return b != nil && b.cfg.Telegram.Enabled && strings.TrimSpace(b.cfg.Telegram.BotToken) != ""
}

// RunLoop 启动 Telegram getUpdates 长轮询循环（支持指令与 Inline 按钮审批）。
func (b *Bot) RunLoop(ctx context.Context) {
	if !b.Enabled() {
		return
	}
	b.logger.Info("Telegram 管理与通知 Bot 已启动")

	var offset int64
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		updates, err := b.getUpdates(ctx, offset, 25)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.logger.Warn("Telegram getUpdates 失败，5 秒后重试", "error", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			b.handleUpdate(ctx, upd)
		}
	}
}

// ===== 实现 service.EventNotifier 与 chain.RateLimitAlertFunc =====

// NotifyOrderPaid 推送订单到账播报（优先路由到该平台专属 tg_chat_id，否则回落到默认通知群/私聊）。
func (b *Bot) NotifyOrderPaid(ctx context.Context, app *model.App, order *model.Order, source string) {
	if !b.Enabled() {
		return
	}
	chatID := b.resolveNotifyChatID(app)
	if chatID == "" {
		return
	}
	appName := order.AppID
	if app != nil && app.Name != "" {
		appName = app.Name
	}
	text := fmt.Sprintf(
		"✅ <b>收 U 到账通知</b>\n"+
			"平台：<code>%s</code>\n"+
			"订单：<code>%s</code> (%s)\n"+
			"链路：<b>%s %s</b>\n"+
			"实收：<b>%s %s</b>（应付 %s）\n"+
			"地址：<code>%s</code>\n"+
			"哈希：<code>%s</code>\n"+
			"来源：<code>%s</code>",
		escapeHTML(appName),
		escapeHTML(order.OrderID), escapeHTML(order.MerchantOrderID),
		strings.ToUpper(order.Chain), order.Token,
		model.FormatAmountMicro(order.PaidAmountMicro), order.Token,
		model.FormatAmountMicro(order.ExpectedAmountMicro),
		escapeHTML(order.ReceiveAddress),
		escapeHTML(order.TxHash),
		escapeHTML(source),
	)
	_ = b.SendMessage(ctx, chatID, text, nil)
}

// NotifyOrderAnomaly 推送少付/多付/迟付异常单，并附带管理员一键补单 Inline 按钮。
func (b *Bot) NotifyOrderAnomaly(ctx context.Context, app *model.App, order *model.Order, reason string) {
	if !b.Enabled() {
		return
	}
	chatID := b.resolveNotifyChatID(app)
	if chatID == "" {
		return
	}
	text := fmt.Sprintf(
		"⚠️ <b>异常入账待人工确认</b>\n"+
			"状态：<b>%s</b>\n"+
			"原因：%s\n"+
			"平台：<code>%s</code>\n"+
			"订单：<code>%s</code> (%s)\n"+
			"链路：<b>%s %s</b>\n"+
			"实收 / 应付：<b>%s / %s</b>\n"+
			"哈希：<code>%s</code>",
		escapeHTML(order.Status),
		escapeHTML(reason),
		escapeHTML(order.AppID),
		escapeHTML(order.OrderID), escapeHTML(order.MerchantOrderID),
		strings.ToUpper(order.Chain), order.Token,
		model.FormatAmountMicro(order.PaidAmountMicro),
		model.FormatAmountMicro(order.ExpectedAmountMicro),
		escapeHTML(order.TxHash),
	)
	markup := map[string]any{
		"inline_keyboard": [][]map[string]string{
			{
				{"text": "✅ 确认补单并发回调", "callback_data": "confirm:" + order.OrderID},
				{"text": "❌ 忽略", "callback_data": "ignore:" + order.OrderID},
			},
		},
	}
	_ = b.SendMessage(ctx, chatID, text, markup)
}

// NotifyWebhookDead 推送 Webhook 重试耗尽死信告警，附带一键重发按钮。
func (b *Bot) NotifyWebhookDead(ctx context.Context, app *model.App, d model.WebhookDelivery) {
	if !b.Enabled() {
		return
	}
	chatID := b.resolveNotifyChatID(app)
	if chatID == "" {
		return
	}
	text := fmt.Sprintf(
		"🚨 <b>Webhook 回调死信告警</b>\n"+
			"订单：<code>%s</code>（平台 %s）\n"+
			"地址：<code>%s</code>\n"+
			"重试：%d 次均失败\n"+
			"错误：<code>%s</code>",
		escapeHTML(d.OrderID), escapeHTML(d.AppID),
		escapeHTML(d.TargetURL),
		d.Attempt,
		escapeHTML(d.LastError),
	)
	markup := map[string]any{
		"inline_keyboard": [][]map[string]string{
			{{"text": "🔁 重新投递回调", "callback_data": "retry_wh:" + d.OrderID}},
		},
	}
	_ = b.SendMessage(ctx, chatID, text, markup)
}

// HandleRateLimitAlert 实现 chain.RateLimitAlertFunc（带节流防刷屏）。
func (b *Bot) HandleRateLimitAlert(chainName, poolName, providerName, reason string) {
	if !b.Enabled() {
		return
	}
	chatID := strings.TrimSpace(b.cfg.Telegram.DefaultNotifyChatID)
	if chatID == "" && len(b.cfg.Telegram.AdminChatIDs) > 0 {
		chatID = strconv.FormatInt(b.cfg.Telegram.AdminChatIDs[0], 10)
	}
	if chatID == "" {
		return
	}

	throttleKey := chainName + ":" + poolName + ":" + providerName
	now := time.Now()
	b.alertMu.Lock()
	if prev, ok := b.lastAlertMap[throttleKey]; ok && now.Sub(prev) < time.Duration(b.cfg.Telegram.AlertThrottleSec)*time.Second {
		b.alertMu.Unlock()
		return
	}
	b.lastAlertMap[throttleKey] = now
	b.alertMu.Unlock()

	text := fmt.Sprintf(
		"⚡ <b>RPC 节点限流自动切换告警</b>\n"+
			"链/池：<code>%s / %s</code>\n"+
			"节点：<code>%s</code>\n"+
			"详情：%s",
		escapeHTML(chainName), escapeHTML(poolName), escapeHTML(providerName), escapeHTML(reason),
	)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = b.SendMessage(ctx, chatID, text, nil)
}

func (b *Bot) resolveNotifyChatID(app *model.App) string {
	if app != nil && strings.TrimSpace(app.TGChatID) != "" {
		return strings.TrimSpace(app.TGChatID)
	}
	if strings.TrimSpace(b.cfg.Telegram.DefaultNotifyChatID) != "" {
		return strings.TrimSpace(b.cfg.Telegram.DefaultNotifyChatID)
	}
	if len(b.cfg.Telegram.AdminChatIDs) > 0 {
		return strconv.FormatInt(b.cfg.Telegram.AdminChatIDs[0], 10)
	}
	return ""
}

// ===== 指令与按钮交互处理 =====

type tgUpdate struct {
	UpdateID      int64            `json:"update_id"`
	Message       *tgMessage       `json:"message"`
	CallbackQuery *tgCallbackQuery `json:"callback_query"`
}

type tgMessage struct {
	MessageID int64  `json:"message_id"`
	Text      string `json:"text"`
	Chat      struct {
		ID int64 `json:"id"`
	} `json:"chat"`
}

type tgCallbackQuery struct {
	ID      string     `json:"id"`
	Data    string     `json:"data"`
	From    struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Message *tgMessage `json:"message"`
}

func (b *Bot) isAdmin(chatID int64) bool {
	if len(b.adminSet) == 0 {
		return false
	}
	_, ok := b.adminSet[chatID]
	return ok
}

func (b *Bot) handleUpdate(ctx context.Context, upd tgUpdate) {
	if upd.CallbackQuery != nil {
		b.handleCallback(ctx, upd.CallbackQuery)
		return
	}
	if upd.Message == nil || strings.TrimSpace(upd.Message.Text) == "" {
		return
	}
	chatID := upd.Message.Chat.ID
	if !b.isAdmin(chatID) {
		return
	}
	reply := b.DispatchCommand(ctx, upd.Message.Text)
	if reply != "" {
		_ = b.SendMessage(ctx, strconv.FormatInt(chatID, 10), reply, nil)
	}
}

func (b *Bot) handleCallback(ctx context.Context, cq *tgCallbackQuery) {
	if !b.isAdmin(cq.From.ID) {
		_ = b.answerCallback(ctx, cq.ID, "无管理员权限")
		return
	}
	parts := strings.SplitN(cq.Data, ":", 2)
	if len(parts) != 2 {
		_ = b.answerCallback(ctx, cq.ID, "无效操作")
		return
	}
	action, orderID := parts[0], parts[1]
	chatID := strconv.FormatInt(cq.From.ID, 10)
	if cq.Message != nil {
		chatID = strconv.FormatInt(cq.Message.Chat.ID, 10)
	}

	switch action {
	case "confirm":
		ord, err := b.orderSvc.ManualConfirmOrder(ctx, orderID)
		if err != nil {
			_ = b.answerCallback(ctx, cq.ID, "补单失败: "+err.Error())
			return
		}
		_ = b.answerCallback(ctx, cq.ID, "已确认补单并触发回调")
		_ = b.SendMessage(ctx, chatID, fmt.Sprintf("✅ 管理员已确认补单：<code>%s</code>（状态：%s）", escapeHTML(ord.OrderID), ord.Status), nil)
	case "retry_wh":
		n, err := b.store.RequeueOrderWebhooks(ctx, orderID)
		if err != nil {
			_ = b.answerCallback(ctx, cq.ID, "重发失败: "+err.Error())
			return
		}
		if b.webhookWorker != nil {
			b.webhookWorker.WakeUp()
		}
		_ = b.answerCallback(ctx, cq.ID, fmt.Sprintf("已重新入队 %d 条回调", n))
	case "ignore":
		_ = b.answerCallback(ctx, cq.ID, "已忽略该告警")
	default:
		_ = b.answerCallback(ctx, cq.ID, "未知操作")
	}
}

// DispatchCommand 解析并执行管理员指令（独立导出便于单元测试）。
func (b *Bot) DispatchCommand(ctx context.Context, rawText string) string {
	fields := strings.Fields(strings.TrimSpace(rawText))
	if len(fields) == 0 {
		return ""
	}
	cmd := strings.ToLower(fields[0])
	if idx := strings.Index(cmd, "@"); idx > 0 {
		cmd = cmd[:idx]
	}

	switch cmd {
	case "/start", "/help":
		return "<b>UWatch 多链收 U 引擎管理指令</b>\n" +
			"• <code>/apps</code> — 查看已接入平台与地址分组\n" +
			"• <code>/addr list [group]</code> — 查看收款地址池\n" +
			"• <code>/addr add &lt;chain&gt; &lt;address&gt; [group] [label]</code> — 新增收款地址\n" +
			"• <code>/addr enable &lt;id&gt;</code> / <code>/addr disable &lt;id&gt;</code> — 平滑启停地址\n" +
			"• <code>/rpc</code> — 查看各链三层 RPC 账号池健康度与 429 统计\n" +
			"• <code>/order &lt;order_id&gt;</code> — 查询订单详情\n" +
			"• <code>/verify &lt;order_id&gt; &lt;tx_hash&gt;</code> — 填入 TxHash 查链上回执核销\n" +
			"• <code>/confirm &lt;order_id&gt;</code> — 人工强制补单\n" +
			"• <code>/pay &lt;app_id&gt; &lt;chain&gt; &lt;token&gt; &lt;amount&gt;</code> — 快捷创建收款单"

	case "/apps":
		apps, err := b.store.ListApps(ctx)
		if err != nil {
			return "查询平台失败: " + escapeHTML(err.Error())
		}
		if len(apps) == 0 {
			return "暂无已配置平台"
		}
		var sb strings.Builder
		sb.WriteString("<b>已接入平台列表</b>\n")
		for _, a := range apps {
			st := "🟢"
			if !a.Enabled {
				st = "⚪"
			}
			sb.WriteString(fmt.Sprintf("%s <code>%s</code> (%s) | 地址池: <code>%s</code> | 匹配: <code>%s</code>\n",
				st, escapeHTML(a.AppID), escapeHTML(a.Name), escapeHTML(a.WalletGroupID), escapeHTML(a.MatchMode)))
		}
		return sb.String()

	case "/addr":
		return b.handleAddrCmd(ctx, fields[1:])

	case "/rpc":
		if b.chainMgr == nil {
			return "链监听器未初始化"
		}
		reports := b.chainMgr.HealthReport()
		var sb strings.Builder
		sb.WriteString("<b>三层 RPC 账号池健康报告</b>\n")
		for _, r := range reports {
			sb.WriteString(fmt.Sprintf("\n<b>[%s]</b> 活跃单: %d | 活跃地址: %d | 最近状态: <code>%s</code>\n",
				strings.ToUpper(r.Chain), r.LastSummary.WatchableOrders, r.LastSummary.ActiveAddresses, escapeHTML(r.LastSummary.Reason)))
			for _, p := range r.Providers {
				icon := "🟢"
				coolInfo := ""
				if !p.Healthy {
					icon = "🟠"
					coolInfo = fmt.Sprintf(" (冷却剩 %ds)", p.CooldownLeftSec)
				}
				sb.WriteString(fmt.Sprintf("  %s [%s] <code>%s</code> req=%d 429=%d%s\n",
					icon, escapeHTML(p.Pool), escapeHTML(p.Name), p.TotalRequests, p.Total429s, coolInfo))
			}
		}
		return sb.String()

	case "/order":
		if len(fields) < 2 {
			return "用法：<code>/order &lt;order_id&gt;</code>"
		}
		ord, err := b.store.GetOrder(ctx, fields[1])
		if err != nil || ord == nil {
			return "未找到订单: <code>" + escapeHTML(fields[1]) + "</code>"
		}
		return fmt.Sprintf(
			"<b>订单详情</b>\n"+
				"ID：<code>%s</code>\n"+
				"商户单号：<code>%s</code> (%s)\n"+
				"链路：<b>%s %s</b>\n"+
				"状态：<b>%s</b>\n"+
				"应付 / 实付：<b>%s / %s</b>\n"+
				"收款地址：<code>%s</code>\n"+
				"交易哈希：<code>%s</code>",
			escapeHTML(ord.OrderID), escapeHTML(ord.MerchantOrderID), escapeHTML(ord.AppID),
			strings.ToUpper(ord.Chain), ord.Token, ord.Status,
			model.FormatAmountMicro(ord.ExpectedAmountMicro), model.FormatAmountMicro(ord.PaidAmountMicro),
			escapeHTML(ord.ReceiveAddress), escapeHTML(ord.TxHash),
		)

	case "/verify":
		if len(fields) < 3 {
			return "用法：<code>/verify &lt;order_id&gt; &lt;tx_hash&gt;</code>"
		}
		ord, res, err := b.orderSvc.VerifyTxForOrder(ctx, fields[1], fields[2])
		if err != nil {
			return "核销异常: " + escapeHTML(err.Error())
		}
		if !res.Verified {
			return fmt.Sprintf("❌ 链上核验未通过（<code>%s</code>）：%s", escapeHTML(res.ErrorCode), escapeHTML(res.ErrorMsg))
		}
		return fmt.Sprintf("✅ 链上回执核验通过！订单 <code>%s</code> 当前状态：<b>%s</b>（实收 %s %s）",
			escapeHTML(ord.OrderID), escapeHTML(ord.Status), model.FormatAmountMicro(ord.PaidAmountMicro), ord.Token)

	case "/confirm":
		if len(fields) < 2 {
			return "用法：<code>/confirm &lt;order_id&gt;</code>"
		}
		ord, err := b.orderSvc.ManualConfirmOrder(ctx, fields[1])
		if err != nil {
			return "补单失败: " + escapeHTML(err.Error())
		}
		return fmt.Sprintf("✅ 已人工确认补单 <code>%s</code>，当前状态：<b>%s</b>", escapeHTML(ord.OrderID), ord.Status)

	case "/pay":
		if len(fields) < 5 {
			return "用法：<code>/pay &lt;app_id&gt; &lt;chain&gt; &lt;token&gt; &lt;amount&gt;</code>"
		}
		ord, _, err := b.orderSvc.CreateOrder(ctx, service.CreateOrderRequest{
			AppID:           fields[1],
			MerchantOrderID: fmt.Sprintf("tg_%d", time.Now().UnixNano()),
			Chain:           fields[2],
			Token:           fields[3],
			AmountStr:       fields[4],
			WebhookProtocol: model.WebhookProtocolV1,
		})
		if err != nil {
			return "创建收款单失败: " + escapeHTML(err.Error())
		}
		payURL := fmt.Sprintf("%s/pay/%s?token=%s", b.cfg.Server.PublicBaseURL, ord.OrderID, ord.StatusToken)
		return fmt.Sprintf(
			"💳 <b>收款单已创建</b>\n"+
				"订单号：<code>%s</code>\n"+
				"网络：<b>%s %s</b>\n"+
				"应付金额：<code>%s</code> %s\n"+
				"收款地址：<code>%s</code>\n"+
				"收银台：%s",
			escapeHTML(ord.OrderID),
			strings.ToUpper(ord.Chain), ord.Token,
			model.FormatAmountMicro(ord.ExpectedAmountMicro), ord.Token,
			escapeHTML(ord.ReceiveAddress),
			escapeHTML(payURL),
		)
	default:
		return "未知指令，发送 <code>/help</code> 查看帮助"
	}
}

func (b *Bot) handleAddrCmd(ctx context.Context, args []string) string {
	if len(args) == 0 || strings.ToLower(args[0]) == "list" {
		group := ""
		if len(args) >= 2 {
			group = args[1]
		}
		addrs, err := b.store.ListWalletAddresses(ctx, group, "")
		if err != nil {
			return "查询地址池失败: " + escapeHTML(err.Error())
		}
		if len(addrs) == 0 {
			return "地址池为空，可用 <code>/addr add &lt;chain&gt; &lt;address&gt; [group]</code> 添加"
		}
		var sb strings.Builder
		sb.WriteString("<b>收款地址池</b>\n")
		for _, a := range addrs {
			icon := "🟢"
			if !a.Enabled {
				icon = "⏸️"
			}
			sb.WriteString(fmt.Sprintf("%s #%d [%s/%s] <code>%s</code> (%s)\n",
				icon, a.ID, escapeHTML(a.GroupID), strings.ToUpper(a.Chain), escapeHTML(a.Address), escapeHTML(a.Label)))
		}
		return sb.String()
	}

	sub := strings.ToLower(args[0])
	switch sub {
	case "add":
		if len(args) < 3 {
			return "用法：<code>/addr add &lt;chain&gt; &lt;address&gt; [group] [label]</code>"
		}
		chainName := strings.ToLower(args[1])
		chCfg, ok := b.cfg.Chains[chainName]
		if !ok {
			return "不支持的链: " + escapeHTML(chainName)
		}
		normAddr, canonHex, err := addrutil.NormalizeAddress(chCfg.Type, args[2])
		if err != nil {
			return "地址格式非法: " + escapeHTML(err.Error())
		}
		group := "default"
		if len(args) >= 4 {
			group = args[3]
		}
		label := ""
		if len(args) >= 5 {
			label = strings.Join(args[4:], " ")
		}
		id, err := b.store.UpsertWalletAddress(ctx, model.WalletAddress{
			GroupID:      group,
			Chain:        chainName,
			Address:      normAddr,
			CanonicalHex: canonHex,
			Label:        label,
			Enabled:      true,
		})
		if err != nil {
			return "添加地址失败: " + escapeHTML(err.Error())
		}
		return fmt.Sprintf("✅ 已添加地址 #%d：[%s/%s] <code>%s</code>", id, escapeHTML(group), strings.ToUpper(chainName), escapeHTML(normAddr))

	case "enable", "disable":
		if len(args) < 2 {
			return fmt.Sprintf("用法：<code>/addr %s &lt;id&gt;</code>", sub)
		}
		id, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return "地址 ID 非法"
		}
		enabled := sub == "enable"
		if err := b.store.SetWalletAddressEnabled(ctx, id, enabled); err != nil {
			return "操作失败: " + escapeHTML(err.Error())
		}
		if enabled {
			return fmt.Sprintf("🟢 已启用地址 #%d", id)
		}
		return fmt.Sprintf("⏸️ 已平滑停用地址 #%d（不再分配新单，已有在途订单继续监听）", id)
	default:
		return "未知子命令，支持 list / add / enable / disable"
	}
}

func (b *Bot) getUpdates(ctx context.Context, offset int64, timeoutSec int) ([]tgUpdate, error) {
	url := fmt.Sprintf("%s/bot%s/getUpdates?offset=%d&timeout=%d", b.cfg.Telegram.APIBase, b.cfg.Telegram.BotToken, offset, timeoutSec)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	var out struct {
		OK     bool       `json:"ok"`
		Result []tgUpdate `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if !out.OK {
		return nil, fmt.Errorf("telegram api error: %s", string(raw))
	}
	return out.Result, nil
}

// SendMessage 向指定 Telegram chat_id 发送 HTML 格式化消息（可选附带 Inline Keyboard）。
func (b *Bot) SendMessage(ctx context.Context, chatID, htmlText string, replyMarkup any) error {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     htmlText,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if replyMarkup != nil {
		payload["reply_markup"] = replyMarkup
	}
	return b.callTelegram(ctx, "sendMessage", payload)
}

func (b *Bot) answerCallback(ctx context.Context, callbackID, text string) error {
	return b.callTelegram(ctx, "answerCallbackQuery", map[string]any{
		"callback_query_id": callbackID,
		"text":              text,
	})
}

func (b *Bot) callTelegram(ctx context.Context, method string, payload map[string]any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/bot%s/%s", b.cfg.Telegram.APIBase, b.cfg.Telegram.BotToken, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
