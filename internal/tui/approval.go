package tui

import tea "charm.land/bubbletea/v2"

// showApproval activates the approval dialog for a single request.
// The run stopwatch pauses while the dialog is up (time waiting on the user
// is not agent time).
func (m *Model) showApproval(msg ToolApprovalRequestMsg) {
	m.beginRunPause()
	m.approvalPending = true
	m.approvalValidate = msg.ValidateTarget
	m.approvalVerifying = false
	m.approvalToolName = msg.Name
	m.approvalToolArgs = msg.Args
	m.approvalRespChan = msg.Resp
	m.approvalIsExternal = msg.IsExternal
	m.approvalIsBillable = msg.IsBillable
	m.approvalWorkerName = msg.WorkerName
	m.approvalWorkerColor = msg.WorkerColor
	m.approvalOptions = append(m.approvalOptions[:0], msg.Options...)
	m.approvalAllowApproveAll = msg.AllowApproveAll && len(m.approvalOptions) == 0
	m.approvalSelected = 0 // Default to "Approve"
	m.textarea.Blur()
	m.refreshViewport()
}

func (m *Model) approvalResponse(approved bool, responseMode ApprovalMode) ToolApprovalResponse {
	response := ToolApprovalResponse{Approved: approved, Mode: responseMode}
	wantedKind := "allow_once"
	if !approved {
		wantedKind = "deny"
	}
	for _, option := range m.approvalOptions {
		if option.Kind == wantedKind {
			response.ResolvedOptionID = option.ID
			break
		}
	}
	return response
}

// showApprovalPromotionFailure keeps the current request pending and surfaces
// only an opaque storage error. Local paths/details remain in the debug log.
func (m *Model) showApprovalPromotionFailure() {
	m.lines = append(m.lines, textLine("   "+toolErrorStyle.Render("⚠ Full access unchanged — could not save mode change")))
	m.refreshViewport()
}

// resolveApproval responds to the current approval dialog and, if there are
// queued requests, immediately shows the next one. When the user selects
// "Approve All" (ModeAuto), all queued requests are auto-approved at once.
func (m *Model) resolveApproval(resp ToolApprovalResponse) {
	m.approvalPending = false
	m.approvalValidate = nil
	m.approvalVerifying = false
	if m.approvalRespChan != nil {
		m.approvalRespChan <- resp
	}

	// If user chose "Approve All", auto-approve everything in the queue.
	if resp.Mode == ModeAuto {
		remaining := make([]ToolApprovalRequestMsg, 0, len(m.approvalQueue))
		for _, queued := range m.approvalQueue {
			if queued.AllowApproveAll && queued.Resp != nil {
				queued.Resp <- ToolApprovalResponse{Approved: true, Mode: ModeAuto}
			} else {
				remaining = append(remaining, queued)
			}
		}
		m.approvalQueue = remaining
		if len(m.approvalQueue) > 0 {
			next := m.approvalQueue[0]
			m.approvalQueue = m.approvalQueue[1:]
			m.showApproval(next)
			return
		}
		m.endRunPause()
		m.textarea.Focus()
		m.refreshViewport()
		return
	}

	// Show next queued approval (the pause stays open), or resume the run
	// stopwatch and restore input focus.
	if len(m.approvalQueue) > 0 {
		next := m.approvalQueue[0]
		m.approvalQueue = m.approvalQueue[1:]
		m.showApproval(next)
	} else {
		m.endRunPause()
		m.textarea.Focus()
		m.refreshViewport()
	}
}

// File and browser checks may involve a remote read. Keep the dialog
// responsive and bind the result to its original one-shot channel.
type promotionChecked struct {
	resp chan ToolApprovalResponse
	err  error
}

func (m *Model) requestPromotion() tea.Cmd {
	if !m.approvalPending || !m.approvalAllowApproveAll || m.approvalVerifying {
		return nil
	}
	validate, resp := m.approvalValidate, m.approvalRespChan
	m.approvalVerifying = true
	if validate == nil {
		m.finishPromotion(promotionChecked{resp: resp})
		return nil
	}
	return func() tea.Msg { return promotionChecked{resp: resp, err: validate()} }
}

func (m *Model) finishPromotion(result promotionChecked) {
	if !m.approvalPending || !m.approvalVerifying || m.approvalRespChan != result.resp {
		return
	}
	m.approvalVerifying = false
	if result.err != nil {
		m.lines = append(m.lines, textLine("   "+toolErrorStyle.Render("Approval expired. Inspect the target before trying again.")))
		m.resolveApproval(ToolApprovalResponse{Expired: true, Mode: ModeManual})
		return
	}
	if err := m.promoteToFullAccess(); err != nil {
		m.showApprovalPromotionFailure()
		return
	}
	m.resolveApproval(m.approvalResponse(true, ModeAuto))
}
