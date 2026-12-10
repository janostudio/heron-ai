package core

import (
	"context"
	"encoding/base64"
	"strings"
	"time"

	"github.com/heron-ai/heron-engine/internal/logging"
	"github.com/heron-ai/heron-engine/internal/transport/im/port"
	"github.com/heron-ai/heron-engine/pkg/types"
)

// handleAction 处理按钮点击：目前只有审批。
func (e *Engine) handleAction(ctx context.Context, a port.InboundAction) {
	if a.Kind != port.ActionKindButton {
		return
	}
	value := strings.TrimSpace(a.Data[port.ButtonActionKey])
	verb, approvalID, ok := strings.Cut(value, ":")
	if !ok || approvalID == "" {
		return
	}
	approved := verb == "approve"

	binding, found := e.bindings.FindByChat(a.Instance, a.Chat.ChatID)
	if !found {
		logging.Warn("im: approval without a bound session", map[string]any{"chat": a.Chat.ChatID})
		return
	}

	// 只有发起这一轮的人可以审批：群聊里其他成员能点按钮会让副作用落到别人身上。
	e.mu.Lock()
	p := e.pending[binding.SessionID]
	owner := ""
	if p != nil {
		owner = p.owner
	}
	e.mu.Unlock()
	if owner != "" && a.User.ID != "" && !strings.EqualFold(owner, a.User.ID) {
		if entry, ok := e.entries[a.Instance]; ok {
			e.sendText(ctx, entry, a.Chat, "只有发起这次请求的人可以审批。")
		}
		return
	}

	if err := e.resumeApproval(ctx, binding.SessionID, approvalID, approved, a.User.ID); err != nil {
		logging.Error("im: resume approval failed", map[string]any{
			"flow_session_id": binding.SessionID,
			"error":           err.Error(),
		})
		if entry, ok := e.entries[a.Instance]; ok {
			e.sendText(ctx, entry, a.Chat, "审批没能提交给引擎："+err.Error())
		}
		return
	}
	// 审批后的回合会产生新事件，占位与投递都由既有订阅负责。
	e.mu.Lock()
	if p := e.pending[binding.SessionID]; p != nil {
		p.intent.Note = "已提交审批，继续执行…"
	}
	e.mu.Unlock()
}

func (e *Engine) resumeApproval(ctx context.Context, sessionID, approvalID string, approved bool, approverID string) error {
	if auditable, ok := e.deps.Runtime.(types.AuditableApprovalFlowRuntime); ok {
		_, err := auditable.ResumeApprovalWithResponse(ctx, sessionID, types.HITLResponse{
			RequestID:  approvalID,
			Approved:   approved,
			ApproverID: approverID,
			Channel:    "im",
			DecidedAt:  time.Now().UTC(),
		})
		return err
	}
	approval, ok := e.deps.Runtime.(types.ApprovalFlowRuntime)
	if !ok {
		return port.ErrUnsupported
	}
	_, err := approval.ResumeApproval(ctx, sessionID, approvalID, approved, "decided in IM")
	return err
}

// buildBlocks 把入站附件转成引擎的上下文块。
//
// 图片走 base64 内联：引擎的 blocks 契约接受这种形状，落盘再引用反而多一步。
func buildBlocks(m port.InboundMessage) []types.ContextBlock {
	if len(m.Media) == 0 {
		return nil
	}
	parts := make([]types.ContentPart, 0, len(m.Media))
	for _, media := range m.Media {
		kind := "image"
		if media.Kind == port.MediaFile {
			kind = "file"
		}
		attachment := types.MediaAttachment{
			Name:       media.FileName,
			MIMEType:   media.MimeType,
			Kind:       kind,
			SourceType: "base64",
			DataBase64: base64.StdEncoding.EncodeToString(media.Data),
			SizeBytes:  int64(len(media.Data)),
		}
		parts = append(parts, types.ContentPart{Type: kind, Media: &attachment})
	}
	return []types.ContextBlock{{Kind: "input", Parts: parts}}
}
