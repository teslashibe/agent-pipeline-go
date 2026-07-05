package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type SlackWebClient struct {
	BotToken     string
	PublicURL    string
	Presentation SlackPresentationConfig
	HTTPClient   *http.Client
	Logger       *slog.Logger
}

type SlackMessagePayload struct {
	Surface  string           `json:"surface,omitempty"`
	Method   string           `json:"method,omitempty"`
	Channel  string           `json:"channel,omitempty"`
	ThreadTS string           `json:"thread_ts,omitempty"`
	TS       string           `json:"ts,omitempty"`
	Text     string           `json:"text,omitempty"`
	Username string           `json:"username,omitempty"`
	IconURL  string           `json:"icon_url,omitempty"`
	Blocks   []map[string]any `json:"blocks,omitempty"`
}

func (p SlackMessagePayload) Map() map[string]any {
	out := map[string]any{}
	if p.Channel != "" {
		out["channel"] = p.Channel
	}
	if p.ThreadTS != "" {
		out["thread_ts"] = p.ThreadTS
	}
	if p.TS != "" {
		out["ts"] = p.TS
	}
	if p.Text != "" {
		out["text"] = p.Text
	}
	if p.Username != "" {
		out["username"] = p.Username
	}
	if p.IconURL != "" {
		out["icon_url"] = p.IconURL
	}
	if len(p.Blocks) > 0 {
		out["blocks"] = p.Blocks
	}
	return out
}

func (c SlackWebClient) PostParent(req IntakeRequest, workspace Workspace) (SlackThreadRef, error) {
	payload := RenderIntakeParentSlackPayload(req, workspace, c.Presentation)
	resp, err := c.call(payload.Method, payload.Map())
	if err != nil {
		return SlackThreadRef{}, err
	}
	ref := SlackThreadRef{
		TeamID:      resp.Team,
		ChannelID:   firstNonEmptyIntake(resp.Channel, payload.Channel),
		ChannelName: payload.Channel,
		ParentTS:    resp.TS,
		ThreadTS:    resp.TS,
	}
	ref.Permalink = c.permalink(ref)
	return ref, nil
}

func (c SlackWebClient) PostReply(thread SlackThreadRef, text string) error {
	payload := RenderSlackReplyPayload(thread, text, "slack_reply", c.Presentation.Identity(IntakeRoleScopingAgent))
	_, err := c.call(payload.Method, payload.Map())
	return err
}

func (c SlackWebClient) UpdateParent(thread SlackThreadRef, state IntakeState) error {
	payload := RenderIntakeStateSlackPayload(thread, state, c.Presentation)
	_, err := c.call(payload.Method, payload.Map())
	return err
}

func (c SlackWebClient) PostPipelineReply(thread SlackThreadRef, text string) error {
	payload := RenderSlackReplyPayload(thread, text, "pipeline_reply", c.Presentation.Identity(IntakeRolePipelineRunner))
	_, err := c.call(payload.Method, payload.Map())
	return err
}

func (c SlackWebClient) PostPersonaPipelineReply(thread SlackThreadRef, text string, identity SlackPresentationIdentity) error {
	payload := RenderSlackReplyPayload(thread, text, "pipeline_reply", identity)
	_, err := c.call(payload.Method, payload.Map())
	return err
}

func (c SlackWebClient) PostTeamDeskReply(thread SlackThreadRef, text string, identity SlackPresentationIdentity) error {
	payload := RenderSlackReplyPayload(thread, text, "team_desk_reply", identity)
	_, err := c.call(payload.Method, payload.Map())
	return err
}

func (c SlackWebClient) UpdatePipelineParent(thread SlackThreadRef, text string) error {
	payload := RenderSlackUpdatePayload(thread, text, "pipeline_parent", SlackPresentationIdentity{})
	_, err := c.call(payload.Method, payload.Map())
	return err
}

type slackAPIResponse struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Channel string `json:"channel,omitempty"`
	TS      string `json:"ts,omitempty"`
	Team    string `json:"team,omitempty"`
}

func (c SlackWebClient) call(method string, payload map[string]any) (slackAPIResponse, error) {
	token := strings.TrimSpace(c.BotToken)
	if token == "" {
		return slackAPIResponse{}, fmt.Errorf("slack api: bot token is required")
	}
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return slackAPIResponse{}, err
	}
	req, err := http.NewRequest(http.MethodPost, "https://slack.com/api/"+method, bytes.NewReader(data))
	if err != nil {
		return slackAPIResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		c.logSlackAPIFailure(method, payload, err)
		return slackAPIResponse{}, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		err := fmt.Errorf("slack api %s: status %d", method, res.StatusCode)
		c.logSlackAPIFailure(method, payload, err)
		return slackAPIResponse{}, err
	}
	var parsed slackAPIResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		err = fmt.Errorf("slack api %s: parse response: %w", method, err)
		c.logSlackAPIFailure(method, payload, err)
		return slackAPIResponse{}, err
	}
	if !parsed.OK {
		err := fmt.Errorf("slack api %s: %s", method, firstNonEmptyIntake(parsed.Error, "not ok"))
		c.logSlackAPIFailure(method, payload, err)
		return slackAPIResponse{}, err
	}
	return parsed, nil
}

func (c SlackWebClient) logSlackAPIFailure(method string, payload map[string]any, err error) {
	channel, _ := payload["channel"].(string)
	threadTS, _ := payload["thread_ts"].(string)
	ts, _ := payload["ts"].(string)
	logger := c.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.ErrorContext(context.Background(), "slack api call failed",
		slog.String("method", method),
		slog.String("channel", channel),
		slog.String("thread_ts", firstNonEmptyIntake(threadTS, ts)),
		slog.String("slack_api_error", err.Error()),
	)
}

func (c SlackWebClient) permalink(thread SlackThreadRef) string {
	base := strings.TrimRight(strings.TrimSpace(c.PublicURL), "/")
	if base == "" || thread.ChannelID == "" || thread.ParentTS == "" {
		return ""
	}
	ts := strings.ReplaceAll(thread.ParentTS, ".", "")
	return fmt.Sprintf("%s/archives/%s/p%s", base, thread.ChannelID, ts)
}

func renderIntakeParentText(req IntakeRequest, workspace Workspace, presentation SlackPresentationConfig) string {
	agent := presentation.Identity(IntakeRoleScopingAgent).DisplayName
	return fmt.Sprintf("%s:\n%s#%d %s\nWorkspace: %s\nPrimary repo: %s\n%s opened this issue thread so scoping, implementation, review, release, and recovery stay together.",
		agent,
		req.Source.Repo,
		req.Source.IssueNumber,
		req.Source.Title,
		firstNonEmptyIntake(workspace.ID, req.WorkspaceHint),
		workspace.PrimaryRepo,
		agent)
}

func renderIntakeStateText(state IntakeState, presentation SlackPresentationConfig) string {
	maintainer := presentation.Identity(IntakeRoleMaintainer).DisplayName
	return fmt.Sprintf("%s#%d is %s.\nMaintainer role: %s",
		state.SourceRepo,
		state.SourceIssue,
		intakeStatusSlackLabel(state.Status),
		maintainer)
}

func intakeStatusSlackLabel(status string) string {
	switch status {
	case IntakeStatusReported, IntakeStatusEnriched, IntakeStatusScoping:
		return "being scoped"
	case IntakeStatusScopedTicket:
		return "ready for approval"
	case IntakeStatusApprovedForDev:
		return "ready for implementation"
	case IntakeStatusHandedOff:
		return "in implementation"
	case IntakeStatusPaused:
		return "paused"
	case IntakeStatusBlocked:
		return "blocked"
	default:
		return "in progress"
	}
}

func RenderIntakeParentSlackPayload(req IntakeRequest, workspace Workspace, presentation SlackPresentationConfig) SlackMessagePayload {
	payload := SlackMessagePayload{
		Surface: "intake_parent",
		Method:  "chat.postMessage",
		Channel: strings.TrimSpace(workspace.SlackChannel),
		Text:    renderIntakeParentText(req, workspace, presentation),
	}
	applySlackPresentationPayload(&payload, presentation.Identity(IntakeRoleScopingAgent))
	return payload
}

func RenderIntakeStateSlackPayload(thread SlackThreadRef, state IntakeState, presentation SlackPresentationConfig) SlackMessagePayload {
	payload := SlackMessagePayload{
		Surface: "intake_state",
		Method:  "chat.update",
		Channel: thread.ChannelID,
		TS:      firstNonEmptyIntake(thread.ParentTS, thread.ThreadTS),
		Text:    renderIntakeStateText(state, presentation),
	}
	applySlackPresentationPayload(&payload, presentation.Identity(IntakeRoleMaintainer))
	return payload
}

func RenderSlackReplyPayload(thread SlackThreadRef, text, surface string, identity SlackPresentationIdentity) SlackMessagePayload {
	payload := SlackMessagePayload{
		Surface:  strings.TrimSpace(surface),
		Method:   "chat.postMessage",
		Channel:  thread.ChannelID,
		ThreadTS: firstNonEmptyIntake(thread.ThreadTS, thread.ParentTS),
		Text:     strings.TrimSpace(text),
	}
	applySlackPresentationPayload(&payload, identity)
	return payload
}

func RenderSlackUpdatePayload(thread SlackThreadRef, text, surface string, identity SlackPresentationIdentity) SlackMessagePayload {
	payload := SlackMessagePayload{
		Surface: strings.TrimSpace(surface),
		Method:  "chat.update",
		Channel: thread.ChannelID,
		TS:      firstNonEmptyIntake(thread.ParentTS, thread.ThreadTS),
		Text:    strings.TrimSpace(text),
	}
	applySlackPresentationPayload(&payload, identity)
	return payload
}

func applySlackPresentationPayload(payload *SlackMessagePayload, identity SlackPresentationIdentity) {
	if payload == nil {
		return
	}
	if name := strings.TrimSpace(identity.DisplayName); name != "" {
		payload.Username = name
	}
	if icon := firstNonEmptyIntake(identity.IconURL, identity.AvatarURL); icon != "" {
		payload.IconURL = icon
	}
}
