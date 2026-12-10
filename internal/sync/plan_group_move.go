package sync

import (
	"context"
	"errors"

	"github.com/xboard-bridge/xboard-xui-bridge/internal/protocol"
	"github.com/xboard-bridge/xboard-xui-bridge/internal/xboard"
)

func (w *bridgeWorker) reportGroupMoves(ctx context.Context, tasks []xboard.PlanGroupMove, users []xboard.User, retireErr error) error {
	report := func(task xboard.PlanGroupMove, blocked string) error {
		return w.xboardC.ReportPlanGroupMove(ctx, w.cfg.XboardNodeID, w.cfg.XboardNodeType, task, blocked)
	}
	if len(tasks) == 0 {
		return report(xboard.PlanGroupMove{}, "")
	}

	// Always read back when there is a task, even if the normal diff was empty.
	latest, err := w.xuiC.GetInbound(ctx, w.cfg.XuiInboundID)
	if err != nil {
		return errors.Join(err, w.reportBlockedGroupMoves(ctx, tasks, "panel_unavailable"))
	}
	actual, err := w.parseExistingManagedClients(latest.RawSettings)
	if err != nil {
		return errors.Join(err, w.reportBlockedGroupMoves(ctx, tasks, "panel_unavailable"))
	}
	retirements, err := w.store.ListRetirements(ctx, w.cfg.Name)
	if err != nil {
		return err
	}
	var reports error
	for _, task := range tasks {
		reason := ""
		if task.Step == "drain" {
			// Failure in retirement also covers an unidentifiable managed client (no baseline).
			if retireErr != nil {
				reason = "retirement_incomplete"
			}
			byID := make(map[int64]xboard.User, len(users))
			for _, user := range users {
				byID[user.ID] = user
			}
			for _, id := range task.SubscriptionIDs {
				for _, retirement := range retirements {
					if retirement.UID == int64(id) && retirement.State != "completed" {
						reason = "retirement_incomplete"
					}
				}
				if user, ok := byID[int64(id)]; ok {
					if _, present := actual[protocol.MakeEmail(user.UUID, w.cfg.XboardNodeID)]; present {
						reason = "retirement_incomplete"
					}
				}
			}
			if reason == "" {
				// Complete any already persisted mixed batch before authorizing the cutover.
				if err := w.flushTraffic(ctx, ""); err != nil {
					reason = "traffic_pending"
				}
			}
		} else {
			byID := make(map[int64]xboard.User, len(users))
			for _, user := range users {
				byID[user.ID] = user
			}
			for _, id := range task.SubscriptionIDs {
				user, wanted := byID[int64(id)]
				if !wanted {
					reason = "client_not_synced"
					break
				}
				got, exists := actual[protocol.MakeEmail(user.UUID, w.cfg.XboardNodeID)]
				if !exists || needsUpdate(got, w.adapter.BuildClient(user, w.cfg)) {
					reason = "client_not_synced"
					break
				}
			}
		}
		reports = errors.Join(reports, report(task, reason))
	}
	return errors.Join(reports, report(xboard.PlanGroupMove{}, ""))
}

func (w *bridgeWorker) reportBlockedGroupMoves(ctx context.Context, tasks []xboard.PlanGroupMove, blocked string) error {
	var result error
	for _, task := range tasks {
		result = errors.Join(result, w.xboardC.ReportPlanGroupMove(ctx, w.cfg.XboardNodeID, w.cfg.XboardNodeType, task, blocked))
	}
	return result
}
