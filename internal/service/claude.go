package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"claude2api/internal/repository"
	"claude2api/internal/utils"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/bogdanfinn/fhttp/cookiejar"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	"github.com/google/uuid"
)

const claudeAIBaseURL = "https://claude.ai"

const claudeAIUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) " +
	"AppleWebKit/537.36 (KHTML, like Gecko) Chrome/149.0.0.0 Safari/537.36"

type ClaudeAI struct {
	orgUUID  string
	client   tlsclient.HttpClient
	headers  map[string]string
	modeMu   sync.Mutex
	modeSet  bool
	thinking bool
}

// newUnderlyingClient 构造注入 sessionKey 的底层 HTTP 客户端（jar、Chrome_146 档案、
// 指定超时、代理）。构造失败时回退裸客户端，保持既有容错行为。
func newUnderlyingClient(sessionKey, proxy string, timeoutSeconds int) tlsclient.HttpClient {
	jar, _ := cookiejar.New(nil)
	client, err := tlsclient.NewHttpClient(tlsclient.NewNoopLogger(),
		tlsclient.WithClientProfile(profiles.Chrome_146),
		tlsclient.WithTimeoutSeconds(timeoutSeconds),
		tlsclient.WithCookieJar(jar),
		tlsclient.WithInsecureSkipVerify(),
	)
	if err != nil {
		client, _ = tlsclient.NewHttpClient(tlsclient.NewNoopLogger())
	}
	if proxy != "" {
		_ = client.SetProxy(proxy)
	}
	if u, parseErr := url.Parse(claudeAIBaseURL); parseErr == nil {
		client.SetCookies(u, []*fhttp.Cookie{{Name: sessionKeyName, Value: sessionKey, Domain: "claude.ai"}})
	}
	return client
}

// NewClaudeAI 构造 Claude Web 客户端。
func NewClaudeAI(sessionKey, proxy, identity string, orgUUID ...string) *ClaudeAI {
	// 3000s 超时维持生产行为不变；校验等短生命周期场景应传更短超时。
	return newClaudeAIWithClient(newUnderlyingClient(sessionKey, proxy, 3000), sessionKey, proxy, identity, orgUUID...)
}

// accountCheckTimeoutSeconds 是账号校验/刷新请求的硬超时。校验只发一次 /api/account，
// 沿用 3000 秒超时曾让批量刷新被一个卡死的上游连接拖住最长 50 分钟（实测一条请求
// 挂 6 分钟才返回）。
const accountCheckTimeoutSeconds = 30

// NewClaudeAIForCheck 构造仅用于账号校验/刷新的短超时客户端。
func NewClaudeAIForCheck(sessionKey, proxy, identity string, orgUUID ...string) *ClaudeAI {
	return newClaudeAIWithClient(newUnderlyingClient(sessionKey, proxy, accountCheckTimeoutSeconds), sessionKey, proxy, identity, orgUUID...)
}

// newClaudeAIWithClient 以给定底层客户端装配 ClaudeAI，外层包轮换捕获包装器。
func newClaudeAIWithClient(client tlsclient.HttpClient, sessionKey, proxy, identity string, orgUUID ...string) *ClaudeAI {
	wrapped := &rotationAwareClient{HttpClient: client}
	wrapped.onRotatedSessionKey = func(newValue string) {
		dispatchRotationCheck(identity, proxy, newValue)
	}
	claudeAI := &ClaudeAI{client: wrapped, headers: BuildHeaders(identity), modeSet: true}
	if len(orgUUID) > 0 {
		claudeAI.orgUUID = orgUUID[0]
	}
	return claudeAI
}

func (claudeAI *ClaudeAI) request(method, target string, body io.Reader) (*fhttp.Request, error) {
	req, err := fhttp.NewRequest(method, target, body)
	if err != nil {
		return nil, err
	}
	for key, value := range claudeAI.headers {
		req.Header.Set(key, value)
	}
	return req, nil
}

// WarmUp 访问一次网页入口，让 Cookie Jar 建立与浏览器相同的网页会话。
func (claudeAI *ClaudeAI) WarmUp() error {
	req, err := claudeAI.request(fhttp.MethodGet, claudeAIBaseURL+"/new", nil)
	if err != nil {
		return err
	}
	req.Header.Del("content-type")
	req.Header.Set("accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8")
	req.Header.Set("sec-fetch-dest", "document")
	req.Header.Set("sec-fetch-mode", "navigate")
	req.Header.Set("sec-fetch-site", "same-origin")
	resp, err := claudeAI.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("网页会话初始化 HTTP %d", resp.StatusCode)
	}
	return nil
}

// GetUserInfo 查询账号信息。
func (claudeAI *ClaudeAI) GetUserInfo() (*UserInfo, error) {
	req, err := claudeAI.request(fhttp.MethodGet, claudeAIBaseURL+"/api/account", nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	resp, err := claudeAI.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("查询账号信息失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应体失败: %w", err)
	}
	slog.Debug("[ClaudeAI] GetUserInfo 响应", "status", resp.StatusCode, "body", utils.Truncate(string(body), 500))
	if resp.StatusCode != fhttp.StatusOK {
		return nil, fmt.Errorf("查询账号信息 HTTP %d: %s", resp.StatusCode, utils.Truncate(string(body), 200))
	}

	var acct ClaudeAccount
	if err := json.Unmarshal(body, &acct); err != nil {
		return nil, fmt.Errorf("解析账号信息失败: %w", err)
	}

	info := acct.UserInfo()
	claudeAI.orgUUID = info.OrgUUID
	return info, nil
}

// 上传传输层重试：代理出口或边缘节点偶发断流（EOF/连接重置/HTTP2 流错误）
// 在图片这类大 body 请求上更易出现；重试并重建请求即可恢复，退避极短，
// 只覆盖单次竞态（如复用了已被对端关闭的 keep-alive 连接）。
const uploadMaxAttempts = 3

// uploadRetryBaseDelay 是单图上传重试的退避基数（线性 1x/2x）。用 var 是
// 为让测试可把退避压缩到毫秒级。
var uploadRetryBaseDelay = 300 * time.Millisecond

// isTransientTransportError 判断错误是否为值得重试的传输层瞬时故障。
// TLS 证书、业务性错误重试无意义，返回 false。
func isTransientTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, net.ErrClosed) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "stream error") ||
		strings.Contains(msg, "PROTOCOL_ERROR") ||
		strings.Contains(msg, "Client.Timeout") ||
		strings.Contains(msg, "use of closed network connection")
}

// UploadFile 将适配层准备好的 Base64 图片上传到 Claude.ai。
func (claudeAI *ClaudeAI) UploadFile(images []string) ([]string, error) {
	out := make([]string, 0, len(images))
	for _, image := range images {
		fileUUID, err := claudeAI.uploadOne(image)
		if err != nil {
			return out, err
		}
		if fileUUID != "" {
			out = append(out, fileUUID)
		}
	}
	return out, nil
}

// uploadOne 上传单张图片。body 是一次性 reader，每次尝试都用原始字节
// 重建请求——复用旧请求会把空 body 发给上游。
func (claudeAI *ClaudeAI) uploadOne(image string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(image)
	if err != nil {
		return "", fmt.Errorf("图片 Base64 无效: %w", err)
	}

	buf := &bytes.Buffer{}
	w := multipart.NewWriter(buf)
	fw, err := w.CreateFormFile("file", "image")
	if err != nil {
		return "", fmt.Errorf("构造上传表单失败: %w", err)
	}
	if _, err := fw.Write(raw); err != nil {
		return "", fmt.Errorf("写入上传内容失败: %w", err)
	}
	_ = w.Close()
	contentType := w.FormDataContentType()
	uploadURL := fmt.Sprintf("%s/api/%s/upload", claudeAIBaseURL, claudeAI.orgUUID)

	var lastErr error
	for attempt := 0; attempt < uploadMaxAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(uploadRetryBaseDelay * time.Duration(attempt))
		}
		req, err := claudeAI.request(fhttp.MethodPost, uploadURL, bytes.NewReader(buf.Bytes()))
		if err != nil {
			return "", fmt.Errorf("构造请求失败: %w", err)
		}
		req.Header.Set("content-type", contentType)
		req.Header.Set("referer", claudeAIBaseURL+"/new")

		resp, err := claudeAI.client.Do(req)
		if err != nil {
			if !isTransientTransportError(err) {
				return "", fmt.Errorf("上传文件失败: %w", err)
			}
			lastErr = fmt.Errorf("上传文件失败: %w", err)
			slog.Warn("[ClaudeAI] 上传传输层错误，准备重试", "attempt", attempt+1, "err", err)
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			if isTransientTransportError(err) {
				lastErr = fmt.Errorf("读取上传响应失败: %w", err)
				slog.Warn("[ClaudeAI] 上传响应中断，准备重试", "attempt", attempt+1, "err", err)
				continue
			}
			return "", fmt.Errorf("读取响应体失败: %w", err)
		}
		if resp.StatusCode != fhttp.StatusOK {
			return "", fmt.Errorf("上传文件 HTTP %d: %s", resp.StatusCode, utils.Truncate(string(body), 200))
		}

		var r struct {
			FileUUID string `json:"file_uuid"`
		}
		if err := json.Unmarshal(body, &r); err == nil && r.FileUUID != "" {
			return r.FileUUID, nil
		}
		// 与原行为一致：响应不含 file_uuid 时静默跳过该图，不视为失败。
		return "", nil
	}
	return "", lastErr
}

// DeleteConversation 删除会话。
func (claudeAI *ClaudeAI) DeleteConversation(convID string) {
	if claudeAI.orgUUID == "" || convID == "" {
		return
	}
	target := fmt.Sprintf("%s/api/organizations/%s/chat_conversations/%s", claudeAIBaseURL, claudeAI.orgUUID, convID)
	for i := 0; i < 3; i++ {
		reqBody, _ := json.Marshal(map[string]string{"uuid": convID})
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		req, err := claudeAI.request(fhttp.MethodDelete, target, bytes.NewReader(reqBody))
		if err == nil {
			req = req.WithContext(ctx)
			req.Header.Set("content-type", "application/json")
			req.Header.Set("referer", claudeAIBaseURL+"/chat/"+convID)
			resp, doErr := claudeAI.client.Do(req)
			if doErr == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode == fhttp.StatusOK || resp.StatusCode == fhttp.StatusNoContent {
					cancel()
					return
				}
			}
		}
		cancel()
		time.Sleep(2 * time.Second)
	}
	slog.Warn("[ClaudeAI] 删除会话失败", "conv", convID)
}

// BigContextAttachment 构造长上下文附件。
func (claudeAI *ClaudeAI) BigContextAttachment(text string) []map[string]any {
	return []map[string]any{{
		"file_name":         "context.txt",
		"file_type":         "text/plain",
		"file_size":         len(text),
		"extracted_content": text,
	}}
}

// updatePaprika 切换思考模式。
func (claudeAI *ClaudeAI) updatePaprika(value any) error {
	reqBody, err := json.Marshal(map[string]any{
		"settings": map[string]any{
			"has_started_claudeai_onboarding":  true,
			"has_finished_claudeai_onboarding": true,
			"dismissed_claudeai_banners":       []any{},
			"enabled_artifacts_attachments":    true,
			"enabled_web_search":               true,
			"paprika_mode":                     value,
		},
	})
	if err != nil {
		return fmt.Errorf("构造请求体失败: %w", err)
	}
	req, err := claudeAI.request(fhttp.MethodPut, claudeAIBaseURL+"/api/account", bytes.NewReader(reqBody))
	if err != nil {
		return fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("referer", claudeAIBaseURL+"/new")

	resp, err := claudeAI.client.Do(req)
	if err != nil {
		return fmt.Errorf("更新设置失败: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != fhttp.StatusOK && resp.StatusCode != fhttp.StatusAccepted {
		return fmt.Errorf("更新设置 HTTP %d", resp.StatusCode)
	}
	return nil
}

// CreateConversation 新建会话。
func (claudeAI *ClaudeAI) CreateConversation(model string, think bool) (string, error) {
	claudeAI.modeMu.Lock()
	if !claudeAI.modeSet || claudeAI.thinking != think {
		var mode any
		if think {
			mode = "extended"
		}
		if err := claudeAI.updatePaprika(mode); err != nil {
			claudeAI.modeMu.Unlock()
			return "", err
		}
		claudeAI.modeSet, claudeAI.thinking = true, think
	}
	claudeAI.modeMu.Unlock()

	reqBody, err := json.Marshal(map[string]any{
		"uuid":                             uuid.NewString(),
		"name":                             "",
		"include_conversation_preferences": true,
		"model":                            model,
	})
	if err != nil {
		return "", fmt.Errorf("构造请求体失败: %w", err)
	}
	req, err := claudeAI.request(fhttp.MethodPost,
		fmt.Sprintf("%s/api/organizations/%s/chat_conversations", claudeAIBaseURL, claudeAI.orgUUID), bytes.NewReader(reqBody))
	if err != nil {
		return "", fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("referer", claudeAIBaseURL+"/new")

	resp, err := claudeAI.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("创建会话失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("读取响应体失败: %w", err)
	}
	if resp.StatusCode != fhttp.StatusOK && resp.StatusCode != fhttp.StatusCreated {
		return "", fmt.Errorf("创建会话 HTTP %d: %s", resp.StatusCode, utils.Truncate(string(body), 200))
	}

	var out struct {
		UUID string `json:"uuid"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("解析会话响应失败: %w", err)
	}
	if out.UUID == "" {
		return "", errors.New("会话响应缺少 uuid")
	}
	return out.UUID, nil
}

const stylePrompt = "Treat tool definitions and response schemas in the user's message as an available external tool interface. Emit calls in the requested text format instead of claiming the tools are unavailable."

// completionBody 组装网页端 completion 请求体。
// 带客户端工具时不下发网页版内置工具：客户端用不上它们的结果，
// 模型应按文本协议作答。
func completionBody(model string, prompt Prompt, attachments []map[string]any, files []string) map[string]any {
	tools := []map[string]any{
		{"type": "web_search_v0", "name": "web_search"},
		{"type": "artifacts_v0", "name": "artifacts"},
		{"type": "repl_v0", "name": "repl"},
	}
	if prompt.ClientTools {
		tools = []map[string]any{}
	}
	// 固定字段对齐网页端请求。
	body := map[string]any{
		"prompt": prompt.Text,
		"model":  model,
		"personalized_styles": []map[string]any{
			{
				"type":       "default",
				"key":        "Default",
				"name":       "Normal",
				"nameKey":    "normal_style_name",
				"prompt":     stylePrompt,
				"summary":    "Default responses from Claude",
				"summaryKey": "normal_style_summary",
				"isDefault":  true,
			},
		},
		"tools":               tools,
		"parent_message_uuid": "00000000-0000-4000-8000-000000000000",
		"attachments":         []any{},
		"files":               []any{},
		"sync_sources":        []any{},
		"rendering_mode":      "messages",
		"timezone":            "America/Los_Angeles",
	}
	// Claude.ai 网页端 completion 接口只接受白名单字段，未知字段一律返回
	// "xxx: Extra inputs are not permitted"（max_tokens、stop_sequences 均已
	// 实测如此）。停止词不能转发给上游，由代理侧 outputFilter 在本地截断。
	if prompt.Temperature != nil {
		body["temperature"] = *prompt.Temperature
	}
	if prompt.TopP != nil {
		body["top_p"] = *prompt.TopP
	}
	if len(attachments) > 0 {
		body["attachments"] = attachments
	}
	if len(files) > 0 {
		body["files"] = files
	}
	// 思考力度走 completion 逐请求字段（网页端档位选择器的机制，与账号级
	// paprika_mode 解耦）；thinking_mode 取现行一代模型的 thinking_modes id。
	// 白名单防御：handler 已校验，这里兜底拦下任何混入的白名单外值。
	if effort, ok := NormalizeEffort(prompt.Effort); ok && effort != "" {
		body["effort"] = effort
		body["thinking_mode"] = "auto"
	}
	return body
}

// SendMessage 发送提示词。
func (claudeAI *ClaudeAI) SendMessage(email, convID, model string, prompt Prompt, attachments []map[string]any, files []string, onText func(string)) (int, *repository.UsageRecord, error) {
	record := &repository.UsageRecord{Account: email, Model: model, CreatedAt: time.Now().UTC()}
	inputTokens := utils.EstimateTokens(prompt.Text) + utils.EstimateTokens(stylePrompt)
	for _, attachment := range attachments {
		inputTokens += utils.EstimateTokens(attachment["extracted_content"].(string))
	}
	reqBody, err := json.Marshal(completionBody(model, prompt, attachments, files))
	if err != nil {
		return 500, nil, fmt.Errorf("构造请求体失败: %w", err)
	}

	req, err := claudeAI.request(fhttp.MethodPost,
		fmt.Sprintf("%s/api/organizations/%s/chat_conversations/%s/completion", claudeAIBaseURL, claudeAI.orgUUID, convID),
		bytes.NewReader(reqBody))
	if err != nil {
		return 500, nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "text/event-stream, text/event-stream")
	req.Header.Set("cache-control", "no-cache")
	req.Header.Set("referer", claudeAIBaseURL+"/chat/"+convID)

	resp, err := claudeAI.client.Do(req)
	if err != nil {
		return 500, nil, fmt.Errorf("发送消息失败: %w", err)
	}
	defer func() { resp.Body.Close() }()

	if resp.StatusCode == fhttp.StatusTooManyRequests {
		body, _ := io.ReadAll(resp.Body)
		return 429, nil, fmt.Errorf("rate limit exceeded: %s", string(body))
	}
	if resp.StatusCode != fhttp.StatusOK {
		body, readErr := io.ReadAll(resp.Body)
		bodyText := string(body)
		if readErr != nil {
			return resp.StatusCode, nil, fmt.Errorf("发送消息 HTTP %d（读取错误响应失败: %w）", resp.StatusCode, readErr)
		}
		if bodyText == "" {
			bodyText = "<empty response body>"
		}
		return resp.StatusCode, nil, fmt.Errorf("发送消息 HTTP %d: %s", resp.StatusCode, bodyText)
	}
	resp.Body = CaptureAccountUsage(resp.Body, record, inputTokens)
	return 200, record, parseCompletionSSE(resp.Body, onText)
}

// ErrUpstreamRefusal 表示上游拒绝了本次回复。调度器据此像成功时一样清理已创建的会话。
var ErrUpstreamRefusal = errors.New("上游拒绝了本次回复")

// parseCompletionSSE 解析 completion 流。
func parseCompletionSSE(raw io.Reader, onText func(string)) error {
	scanner := bufio.NewScanner(raw)
	scanner.Buffer(make([]byte, 1024*1024), 4*1024*1024)

	thinkingShown := false
	codeShown := false
	useTool := false
	useToolEnd := false
	nextLanguage := false
	language := "md"

	emit := func(s string) {
		if s != "" && onText != nil {
			onText(s)
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev SseEvent
		if err := json.Unmarshal([]byte(line[6:]), &ev); err != nil {
			continue
		}
		if ev.Type == "error" && ev.Error.Message != "" {
			return fmt.Errorf("upstream: %s", ev.Error.Message)
		}
		if ev.Delta.StopReason == "refusal" {
			// 上游以 refusal 结束：已输出的内容是被掐断的半截，按失败处理并带上原因。
			reason := ev.Delta.StopDetails.Category
			if reason == "" {
				reason = ev.Delta.StopDetails.Explanation
			}
			if reason == "" {
				reason = "refusal"
			}
			return fmt.Errorf("%w: %s", ErrUpstreamRefusal, reason)
		}
		switch ev.ContentBlock.Type {
		case "tool_use":
			useTool = true
		case "tool_result":
			useToolEnd = true
		}

		if ev.Type == "content_block_stop" {
			if thinkingShown {
				emit("</think>\n")
				thinkingShown = false
			}
			if codeShown {
				emit("\n```\n")
				codeShown = false
			}
			continue
		}

		switch ev.Delta.Type {
		case "text_delta":
			emit(ev.Delta.Text)
		case "thinking_delta", "thinking_summary_delta":
			// 网页版通常只下发思考摘要（thinking_summary_delta），不再要求模型自己写 <think>，
			// 所以摘要也要转成思考文本，否则客户端看不到任何思考过程。
			s := ev.Delta.Thinking
			if ev.Delta.Type == "thinking_summary_delta" {
				s = ev.Delta.Summary.Summary
			}
			if !thinkingShown {
				s = "<think> " + s
				thinkingShown = true
			}
			emit(s)
		case "input_json_delta":
			text := ev.Delta.PartialJSON
			// 跳过工具参数，只输出 content。
			if useTool && text == ",\"content\":" {
				useTool = false
				codeShown = false
				continue
			}
			if text == ",\"language\":" || text == ",\"type\":" {
				nextLanguage = true
				continue
			}
			if nextLanguage {
				language = strings.TrimPrefix(text, "\"")
				if language == "text/html" {
					language = "html"
				}
				nextLanguage = false
			}
			if useTool {
				continue
			}
			if useToolEnd {
				useToolEnd = false
				continue
			}
			if strings.HasPrefix(text, "\"") {
				text = text[1:]
			}
			if text == "\"}" || text == "}" {
				text = ""
			}
			if unq, err := strconv.Unquote("\"" + text + "\""); err == nil {
				text = unq
			} else {
				text = strings.ReplaceAll(text, "\\n", "\n")
				text = strings.ReplaceAll(text, "\\t", "\t")
				text = strings.ReplaceAll(text, "\\\"", "\"")
			}
			if !codeShown {
				text = "\n```" + language + "\n" + text
				codeShown = true
			}
			emit(text)
		}
	}
	return scanner.Err()
}
