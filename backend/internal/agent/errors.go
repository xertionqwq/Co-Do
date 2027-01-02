package agent

import "errors"

// ProviderError 携带白名单受控错误码与脱敏后的中文提示，防止底层网络或上游原始报文泄露到账本和广播。
type ProviderError struct{ Code, Message string }

func (e *ProviderError) Error() string { return e.Message }

// 仅接受本地定义的错误码。即便适配器返回同型错误，也不信任它携带的消息。
var errorMessages = map[string]string{
	"CONTEXT_TOO_LONG":    "上下文超出模型窗口，请缩短任务或切换到更大窗口的模型",
	"AUTH_FAILED":         "模型鉴权失败，请检查密钥",
	"QUOTA_EXHAUSTED":     "模型账户余额不足或额度已耗尽",
	"RATE_LIMITED":        "模型请求频率受限，请稍后重试",
	"UPSTREAM_ERROR":      "上游模型服务异常或请求被拒绝",
	"INTERNAL_ERROR":      "保存或读取会话记录失败",
	"NETWORK_ERROR":       "无法连接模型服务",
	"INVALID_STREAM":      "模型响应不完整或格式错误",
	"OUTPUT_TRUNCATED":    "模型输出达到长度上限，响应已截断",
	"CONTENT_FILTERED":    "模型输出被内容过滤器拦截",
	"RUN_TIMEOUT":         "运行总时长超时",
	"STEP_TIMEOUT":        "单步运行超时",
	"STREAM_IDLE_TIMEOUT": "模型响应长时间无输出，已超时中止",
	"TOOL_TIMEOUT":        "单次工具调用超时",
	"TOOL_FAILURE_LIMIT":  "连续工具调用失败，已熔断",
	"STEP_LIMIT":          "已达到最大步数上限",
	"TOOL_CALL_LIMIT":     "单步工具调用超过 8 次上限",
	"CANCELED":            "运行已取消",
	"SERVICE_SHUTDOWN":    "服务停机，运行已取消",
	"RUN_INTERRUPTED":     "服务重启导致任务中断",
}

func providerError(code string) *ProviderError {
	if _, ok := errorMessages[code]; !ok {
		code = "UPSTREAM_ERROR"
	}
	return &ProviderError{Code: code, Message: errorMessages[code]}
}

func errorCode(err error) string {
	var e *ProviderError
	if errors.As(err, &e) && e != nil {
		return providerError(e.Code).Code
	}
	return "UPSTREAM_ERROR"
}

// Public 供 HTTP 边界按白名单重新生成错误，绝不透传适配器提供的消息。
func (e *ProviderError) Public() *ProviderError {
	return providerError(errorCode(e))
}
