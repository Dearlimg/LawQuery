package controller

import (
	"mime"
	"net/http"
	"strconv"
	"strings"

	"LawQuery/internal/logic/consultation"
	"LawQuery/internal/status"
	"github.com/gin-gonic/gin"
)

const consultationEventStream = "text/event-stream"

func wantsConsultationStream(request *http.Request) bool {
	for _, value := range request.Header.Values("Accept") {
		for entry := range strings.SplitSeq(value, ",") {
			media, params, err := mime.ParseMediaType(entry)
			if err != nil || media != consultationEventStream {
				continue
			}
			if params["q"] == "" {
				return true
			}
			quality, err := strconv.ParseFloat(params["q"], 64)
			if err == nil && quality > 0 && quality <= 1 {
				return true
			}
		}
	}
	return false
}

func startConsultationStream(c *gin.Context) {
	c.Header("Content-Type", consultationEventStream+"; charset=utf-8")
	c.Header("Cache-Control", "no-store, no-transform")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
}

func writeConsultationProgress(c *gin.Context, stage consultation.Progress) {
	c.SSEvent("progress", struct {
		Stage consultation.Progress `json:"stage"`
	}{Stage: stage})
	c.Writer.Flush()
}

func writeConsultationResult(c *gin.Context, code status.Code, result consultation.Result) {
	for _, issue := range result.Issues {
		c.SSEvent("issue", issue)
		c.Writer.Flush()
	}
	_, body := responseEnvelope(c, code, result)
	c.SSEvent("result", body)
	c.Writer.Flush()
}
