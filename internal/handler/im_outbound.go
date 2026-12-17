package handler

import (
	"errors"
	"net/http"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// imOutboundErrors maps outreach failures to a status and a stable code. The
// caller branches on the code. A follow-up job, for one, treats peer_replied
// as done and in_doubt as a case for a person. The message is for people
// reading logs.
var imOutboundErrors = []struct {
	err    error
	status int
	code   string
}{
	{im.ErrOutboundBadRequest, http.StatusBadRequest, "bad_request"},
	{im.ErrOutboundUnsupported, http.StatusBadRequest, "unsupported_platform"},
	{im.ErrOutboundChannelNotFound, http.StatusNotFound, "channel_not_found"},
	{im.ErrOutboundNoConversation, http.StatusNotFound, "no_conversation"},
	{im.ErrOutboundNotRunning, http.StatusConflict, "not_running"},
	{im.ErrOutboundHumanHandling, http.StatusConflict, "human_handling"},
	{im.ErrOutboundPeerReplied, http.StatusConflict, "peer_replied"},
	{im.ErrOutboundInDoubt, http.StatusConflict, "in_doubt"},
	{im.ErrOutboundNotOnPlatform, http.StatusUnprocessableEntity, "not_on_whatsapp"},
	{im.ErrOutboundPeerNotAllowed, http.StatusUnprocessableEntity, "not_allowed"},
	{im.ErrOutboundSendFailed, http.StatusBadGateway, "send_failed"},
}

func writeIMOutboundError(c *gin.Context, err error) {
	for _, e := range imOutboundErrors {
		if errors.Is(err, e.err) {
			c.JSON(e.status, gin.H{"error": err.Error(), "code": e.code})
			return
		}
	}
	logger.Errorf(c.Request.Context(), "[IM] Outbound request failed: %v", err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal error", "code": "internal"})
}

// SendIMOutbound sends the first message to a WhatsApp number that may never
// have written to the channel. The person's reply continues the same
// conversation with the channel's agent, which sees the opening as its own
// earlier answer. Admin-only, like manual replies, because the message goes
// to an outside person under the bot's identity.
//
// SendIMOutbound godoc
// @Summary      向 IM 用户主动发送首条消息
// @Description  通过 WhatsApp 渠道向从未来信的号码发送一条开场消息，并记为渠道智能体自己的一轮回答；对方回复后由同一对话中的智能体接续。key 为幂等键：同一号码同一 key 只发送一次，重复请求返回首次结果（replayed=true）。错误响应带稳定的 code 字段
// @Tags         IM 渠道
// @Accept       json
// @Produce      json
// @Param        id       path      string                  true  "渠道 ID"
// @Param        request  body      map[string]interface{}  true  "phone（含国家码的数字，不带 +）、content、key，可选 check_number（默认 true）、unless_replied_after（RFC3339）、note"
// @Success      200      {object}  map[string]interface{}  "session_id/message_id/jid/sent_at/replayed"
// @Failure      400      {object}  map[string]interface{}  "bad_request / unsupported_platform"
// @Failure      404      {object}  map[string]interface{}  "channel_not_found"
// @Failure      409      {object}  map[string]interface{}  "not_running / human_handling / peer_replied / in_doubt"
// @Failure      422      {object}  map[string]interface{}  "not_on_whatsapp / not_allowed"
// @Failure      502      {object}  map[string]interface{}  "send_failed"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /im-channels/{id}/outbound [post]
func (h *IMHandler) SendIMOutbound(c *gin.Context) {
	tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	var body struct {
		Phone   string `json:"phone"`
		Content string `json:"content"`
		Key     string `json:"key"`
		// A pointer, so an omitted check_number can mean true.
		CheckNumber        *bool      `json:"check_number"`
		UnlessRepliedAfter *time.Time `json:"unless_replied_after"`
		Note               string     `json:"note"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error(), "code": "bad_request"})
		return
	}
	req := im.OutboundRequest{
		Phone:              body.Phone,
		Content:            body.Content,
		Key:                body.Key,
		CheckNumber:        body.CheckNumber == nil || *body.CheckNumber,
		UnlessRepliedAfter: body.UnlessRepliedAfter,
		Note:               body.Note,
	}
	result, err := h.imService.SendOutbound(c.Request.Context(), tenantID, c.Param("id"), req)
	if err != nil {
		writeIMOutboundError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": result})
}

// GetIMPeerConversation finds one person's current conversation with the
// channel's agent, so a caller can follow it by phone number instead of
// keeping a session ID that a /clear makes stale.
//
// GetIMPeerConversation godoc
// @Summary      按对方 ID 查询 IM 对话
// @Description  返回指定用户（WhatsApp 为不带 + 的号码）在该渠道与渠道智能体的当前私聊对话：会话 ID、接管状态、最近消息时间与角色、未读数
// @Tags         IM 渠道
// @Produce      json
// @Param        id       path      string                  true  "渠道 ID"
// @Param        user_id  path      string                  true  "对方用户 ID"
// @Success      200      {object}  map[string]interface{}  "对话状态"
// @Failure      404      {object}  map[string]interface{}  "channel_not_found / no_conversation"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /im-channels/{id}/peers/{user_id} [get]
func (h *IMHandler) GetIMPeerConversation(c *gin.Context) {
	tenantID, ok := c.Request.Context().Value(types.TenantIDContextKey).(uint64)
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	conv, err := h.imService.GetPeerConversation(c.Request.Context(), tenantID, c.Param("id"), c.Param("user_id"))
	if err != nil {
		writeIMOutboundError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": conv})
}
