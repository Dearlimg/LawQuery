package controller

import (
	"crypto/rand"
	"net/http"

	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
)

const requestIDHeader = "X-Request-ID"

type responseInfo struct {
	HTTP    int
	Message string
}

var responses = map[status.Code]responseInfo{
	status.Created:             {HTTP: http.StatusCreated, Message: "创建成功"},
	status.OK:                  {HTTP: http.StatusOK, Message: "成功"},
	status.Degraded:            {HTTP: http.StatusOK, Message: "部分功能暂不可用"},
	status.CancelRequested:     {HTTP: http.StatusAccepted, Message: "已请求停止"},
	status.BadRequest:          {HTTP: http.StatusBadRequest, Message: "请检查请求参数"},
	status.Forbidden:           {HTTP: http.StatusForbidden, Message: "请求来源不受信任"},
	status.NotFound:            {HTTP: http.StatusNotFound, Message: "会话或请求不存在"},
	status.MethodNotAllowed:    {HTTP: http.StatusMethodNotAllowed, Message: "此接口不支持该 HTTP 方法"},
	status.IdempotencyConflict: {HTTP: http.StatusConflict, Message: "该请求键已用于不同的内容"},
	status.RunInProgress:       {HTTP: http.StatusConflict, Message: "当前会话还有一轮咨询正在运行"},
	status.PayloadTooLarge:     {HTTP: http.StatusRequestEntityTooLarge, Message: "请求内容过长"},
	status.UnsupportedMedia:    {HTTP: http.StatusUnsupportedMediaType, Message: "请求必须使用 application/json"},
	status.QuotaExhausted:      {HTTP: http.StatusTooManyRequests, Message: "本日模型额度已用尽，可继续查阅原文"},
	status.RateLimited:         {HTTP: http.StatusTooManyRequests, Message: "服务当前繁忙，或会话已达到本轮限额"},
	status.InternalError:       {HTTP: http.StatusInternalServerError, Message: "服务发生了内部错误"},
	status.Unavailable:         {HTTP: http.StatusServiceUnavailable, Message: "必要依赖暂不可用"},
	status.ModelUnavailable:    {HTTP: http.StatusServiceUnavailable, Message: "问答模型暂不可用"},
	status.CorpusUnavailable:   {HTTP: http.StatusServiceUnavailable, Message: "审核资料库暂不可用"},
	status.ConsultationTimeout: {HTTP: http.StatusGatewayTimeout, Message: "咨询超时"},
}

type envelope struct {
	Code      status.Code `json:"code"`
	Message   string      `json:"message"`
	Data      any         `json:"data"`
	RequestID string      `json:"request_id"`
}

func respond(c *gin.Context, code status.Code, data any) {
	httpCode, body := responseEnvelope(c, code, data)
	c.Header("Cache-Control", "no-store")
	c.JSON(httpCode, body)
}

func responseEnvelope(c *gin.Context, code status.Code, data any) (int, envelope) {
	details, ok := responses[code]
	if !ok {
		code, details = status.InternalError, responses[status.InternalError]
	}
	return details.HTTP, envelope{
		Code: code, Message: details.Message, Data: data, RequestID: c.Writer.Header().Get(requestIDHeader),
	}
}

func requestMetadata(c *gin.Context) {
	c.Header(requestIDHeader, rand.Text())
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	c.Next()
}
