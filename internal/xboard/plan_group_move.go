package xboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

const planGroupMovePath = "/api/v2/server/traffic/plan-group-move"

type PlanGroupMove struct {
	ID              int64  `json:"id"`
	Step            string `json:"step"`
	Proof           string `json:"proof"`
	SubscriptionIDs []int  `json:"subscription_ids"`
}

type planGroupMoveReport struct {
	ID      int64  `json:"id,omitempty"`
	Step    string `json:"step,omitempty"`
	Proof   string `json:"proof,omitempty"`
	Blocked string `json:"blocked,omitempty"`
}

// PlanGroupMoves leaves bridges compatible with a server that has not deployed the new endpoint.
func (c *Client) PlanGroupMoves(ctx context.Context, nodeID int, nodeType string) ([]PlanGroupMove, bool, error) {
	resp, err := c.do(ctx, http.MethodGet, planGroupMovePath, c.baseQuery(nodeID, nodeType), nil)
	if err != nil {
		return nil, false, err
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, false, nil
	}
	if err := assertHTTPOK(resp, "traffic/plan-group-move"); err != nil {
		return nil, false, err
	}

	var result struct {
		Data []PlanGroupMove `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, false, err
	}
	if result.Data == nil {
		return nil, false, fmt.Errorf("missing plan-group-move data")
	}
	for _, move := range result.Data {
		if move.ID < 1 || len(move.Proof) != 64 || (move.Step != "drain" && move.Step != "target" && move.Step != "restore") {
			return nil, false, fmt.Errorf("invalid plan-group-move task")
		}
	}
	return result.Data, true, nil
}

func (c *Client) ReportPlanGroupMove(ctx context.Context, nodeID int, nodeType string, move PlanGroupMove, blocked string) error {
	body := planGroupMoveReport{ID: move.ID, Step: move.Step, Proof: move.Proof, Blocked: blocked}
	resp, err := c.do(ctx, http.MethodPost, planGroupMovePath, c.baseQuery(nodeID, nodeType), body)
	if err != nil {
		return err
	}
	defer drainAndClose(resp.Body)
	if err := assertHTTPOK(resp, "traffic/plan-group-move report"); err != nil {
		return err
	}
	var result struct {
		Data bool `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return err
	}
	if !result.Data {
		return fmt.Errorf("plan group move changed before acknowledgement")
	}
	return nil
}
