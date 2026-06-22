package pipeline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type SlackWebClient struct {
	BotToken     string
	PublicURL    string
	Presentation SlackPresentationConfig
	HTTPClient   *http.Client
}

func (c SlackWebClient) PostParent(req IntakeRequest, workspace Workspace) (SlackThreadRef, error) {
	text := renderIntakeParentText(req, workspace, c.Presentation)
	channel := strings.TrimSpace(workspace.SlackChannel)
	payload := map[string]any{
		"channel": channel,
		"text":    text,
	}
	applySlackPresentationPayload(payload, c.Presentation.Identity(IntakeRoleScopingAgent))
	resp, err := c.call("chat.postMessage", payload)
	if err != nil {
		return SlackThreadRef{}, err
	}
	ref := SlackThreadRef{
		TeamID:      resp.Team,
		ChannelID:   firstNonEmptyIntake(resp.Channel, channel),
		ChannelName: channel,
		ParentTS:    resp.TS,
		ThreadTS:    resp.TS,
	}
	ref.Permalink = c.permalink(ref)
	return ref, nil
}

func (c SlackWebClient) PostReply(thread SlackThreadRef, text string) error {
	payload := map[string]any{
		"channel":   thread.ChannelID,
		"thread_ts": firstNonEmptyIntake(thread.ThreadTS, thread.ParentTS),
		"text":      text,
	}
	applySlackPresentationPayload(payload, c.Presentation.Identity(IntakeRolePipelineRunner))
	_, err := c.call("chat.postMessage", payload)
	return err
}

func (c SlackWebClient) UpdateParent(thread SlackThreadRef, state IntakeState) error {
	payload := map[string]any{
		"channel": thread.ChannelID,
		"ts":      firstNonEmptyIntake(thread.ParentTS, thread.ThreadTS),
		"text":    renderIntakeStateText(state, c.Presentation),
	}
	applySlackPresentationPayload(payload, c.Presentation.Identity(IntakeRoleMaintainer))
	_, err := c.call("chat.update", payload)
	return err
}

func (c SlackWebClient) PostPipelineReply(thread SlackThreadRef, text string) error {
	return c.PostReply(thread, text)
}

func (c SlackWebClient) UpdatePipelineParent(thread SlackThreadRef, text string) error {
	_, err := c.call("chat.update", map[string]any{
		"channel": thread.ChannelID,
		"ts":      firstNonEmptyIntake(thread.ParentTS, thread.ThreadTS),
		"text":    text,
	})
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
		return slackAPIResponse{}, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return slackAPIResponse{}, fmt.Errorf("slack api %s: status %d", method, res.StatusCode)
	}
	var parsed slackAPIResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return slackAPIResponse{}, fmt.Errorf("slack api %s: parse response: %w", method, err)
	}
	if !parsed.OK {
		return slackAPIResponse{}, fmt.Errorf("slack api %s: %s", method, firstNonEmptyIntake(parsed.Error, "not ok"))
	}
	return parsed, nil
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
	return fmt.Sprintf("%s intake: %s#%d %s\nWorkspace: %s\nPrimary repo: %s\n%s is ready to scope this issue.",
		firstNonEmptyIntake(workspace.DisplayName, workspace.ID),
		req.Source.Repo,
		req.Source.IssueNumber,
		req.Source.Title,
		firstNonEmptyIntake(workspace.ID, req.WorkspaceHint),
		workspace.PrimaryRepo,
		agent)
}

func renderIntakeStateText(state IntakeState, presentation SlackPresentationConfig) string {
	maintainer := presentation.Identity(IntakeRoleMaintainer).DisplayName
	return fmt.Sprintf("Intake %s for %s#%d is %s.\nMaintainer role: %s",
		state.ID,
		state.SourceRepo,
		state.SourceIssue,
		state.Status,
		maintainer)
}

func applySlackPresentationPayload(payload map[string]any, identity SlackPresentationIdentity) {
	if name := strings.TrimSpace(identity.DisplayName); name != "" {
		payload["username"] = name
	}
	if icon := firstNonEmptyIntake(identity.IconURL, identity.AvatarURL); icon != "" {
		payload["icon_url"] = icon
	}
}
