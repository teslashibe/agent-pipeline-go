package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type SlackHTTPServer struct {
	SigningSecret string
	ReplayWindow  time.Duration
	Intake        SlackIntakeAdapter
	Pipeline      SlackPipelineAdapter
	IntakeService *IntakeService
	TeamDesk      *SlackTeamDeskService
	StartWorker   func(context.Context, string, bool) error
	Now           func() time.Time
}

func NewSlackHTTPServerFromConfig(cfg SlackServerConfig, gh interface {
	HandoffGitHubClient
	ScopedTicketGitHubClient
	IssueDiscoveryGitHubReader
}) (*SlackHTTPServer, error) {
	if err := cfg.ValidateRuntime(); err != nil {
		return nil, err
	}
	intakeStore := NewIntakeDiskStore()
	if err := intakeStore.EnsureDir(); err != nil {
		return nil, err
	}
	pipelineStore := NewDiskStore()
	if err := pipelineStore.EnsureDir(); err != nil {
		return nil, err
	}
	workspaces, err := LoadWorkspaceRegistry(cfg.WorkspaceRegistryPath)
	if err != nil {
		return nil, err
	}
	slackClient := SlackWebClient{
		BotToken:     cfg.BotToken,
		PublicURL:    cfg.PublicURL,
		Presentation: cfg.Presentation,
	}
	identity := NewSlackIdentityMapper(cfg.IdentityMappings)
	starter := PipelineStarterFunc(func(ctx context.Context, pcfg PipelineConfig) (string, error) {
		pcfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", pcfg.Provider, pcfg.IssueNumber, time.Now().UnixNano())
		if err := pipelineStore.EnsureDir(); err != nil {
			return "", err
		}
		if err := pipelineStore.WriteConfig(pcfg.PipelineID, pcfg); err != nil {
			return "", err
		}
		if err := StartWorker(context.Background(), pcfg.PipelineID, false, WorkerStarterConfig{WorkerBin: cfg.WorkerBin}); err != nil {
			return "", err
		}
		return pcfg.PipelineID, nil
	})
	scoped := &ScopedTicketService{GitHub: gh, Store: intakeStore}
	handoff := &HandoffService{
		GitHub:       gh,
		Slack:        slackClient,
		Store:        intakeStore,
		Workspaces:   workspaces,
		Starter:      starter,
		Presentation: cfg.Presentation,
	}
	input := HandoffInput{
		RepoDir:                   cfg.RepoDir,
		WorktreeParent:            cfg.WorktreeParent,
		RulesDir:                  cfg.RulesDir,
		InjectAll:                 cfg.InjectAll,
		RemoveWorktree:            cfg.RemoveWorktree,
		AutoCommitProviderChanges: cfg.AutoCommitChanges,
		StageTimeout:              cfg.StageTimeout,
		Timeout:                   cfg.Timeout,
	}
	return &SlackHTTPServer{
		SigningSecret: cfg.SigningSecret,
		Intake: SlackIntakeAdapter{
			Store:        intakeStore,
			Identity:     identity,
			ScopedTicket: scoped,
			Handoff:      handoff,
			HandoffInput: input,
		},
		Pipeline: SlackPipelineAdapter{Store: pipelineStore, Identity: identity},
		IntakeService: &IntakeService{
			Store:      intakeStore,
			Workspaces: workspaces,
			Slack:      slackClient,
		},
		TeamDesk: &SlackTeamDeskService{
			Discovery: IssueDiscoveryService{
				GitHub:        gh,
				Workspaces:    workspaces,
				IntakeStore:   intakeStore,
				PipelineStore: pipelineStore,
				Labels:        []string{DefaultIntakeReadyLabel, ScopedTicketLabel, ReadyForDevLabel, "agent:blocked", "agent:running", "needs-review"},
			},
			Intake: &IntakeService{
				Store:      intakeStore,
				Workspaces: workspaces,
				Slack:      slackClient,
			},
			Handoff:      handoff,
			HandoffInput: input,
			Identity:     identity,
			Slack:        slackClient,
			Presentation: cfg.Presentation,
		},
		StartWorker: func(ctx context.Context, id string, resume bool) error {
			return StartWorker(context.Background(), id, resume, WorkerStarterConfig{WorkerBin: cfg.WorkerBin})
		},
	}, nil
}

func (s *SlackHTTPServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/slack/events", s.handleEvents)
	mux.HandleFunc("/slack/interactivity", s.handleInteractivity)
	mux.HandleFunc("/slack/commands", s.handleCommand)
	return mux
}

func (s *SlackHTTPServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *SlackHTTPServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verifiedBody(w, r)
	if !ok {
		return
	}
	var payload struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid event payload"})
		return
	}
	if payload.Type == "url_verification" {
		writeJSON(w, http.StatusOK, map[string]string{"challenge": payload.Challenge})
		return
	}
	if payload.Type == "event_callback" && s.TeamDesk != nil {
		event, handled, err := parseSlackTeamDeskEvent(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, slackError(err))
			return
		}
		if handled {
			if _, err := s.TeamDesk.Handle(r.Context(), event); err != nil {
				writeJSON(w, statusForCommandError(err), slackError(err))
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *SlackHTTPServer) handleInteractivity(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verifiedBody(w, r)
	if !ok {
		return
	}
	interaction, err := ParseSlackInteraction(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, slackError(err))
		return
	}
	if strings.TrimSpace(interaction.PipelineID) != "" {
		result, err := s.Pipeline.HandleInteraction(body)
		if err != nil {
			writeJSON(w, statusForCommandError(err), slackError(err))
			return
		}
		if result.Resume && result.Status != "duplicate" && s.StartWorker != nil {
			if err := s.StartWorker(r.Context(), interaction.PipelineID, true); err != nil {
				writeJSON(w, http.StatusInternalServerError, slackError(err))
				return
			}
		}
		writeJSON(w, http.StatusOK, slackCommandResponse(result.Status, result.Message, result))
		return
	}
	result, err := s.Intake.HandleInteraction(body)
	if err != nil {
		writeJSON(w, statusForCommandError(err), slackError(err))
		return
	}
	writeJSON(w, http.StatusOK, slackCommandResponse(result.Status, result.Message, result))
}

func (s *SlackHTTPServer) handleCommand(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verifiedBody(w, r)
	if !ok {
		return
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid command payload"})
		return
	}
	req, err := intakeRequestFromSlackCommand(values)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, slackError(err))
		return
	}
	if s.IntakeService == nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "intake service is not configured"})
		return
	}
	state, resumed, err := s.IntakeService.OpenOrResumeSlackThread(req)
	if err != nil {
		writeJSON(w, statusForCommandError(err), slackError(err))
		return
	}
	threadURL := strings.TrimSpace(state.Slack.Permalink)
	response := map[string]any{
		"ok":        true,
		"intake_id": state.ID,
		"state":     state.Status,
		"duplicate": resumed,
		"text":      slackIntakeCommandText(state.ID, resumed, threadURL),
	}
	if threadURL != "" {
		response["thread_url"] = threadURL
	}
	writeJSON(w, http.StatusOK, response)
}

func slackIntakeCommandText(intakeID string, resumed bool, threadURL string) string {
	if resumed {
		if threadURL != "" {
			return fmt.Sprintf("Scope Cat: I found the existing issue thread and resumed it: %s", threadURL)
		}
		return "Scope Cat: I found the existing issue thread and resumed it."
	}
	return "Scope Cat: I opened an issue thread and posted the first scoping note."
}

type slackEventEnvelope struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Event     struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		Channel     string `json:"channel"`
		User        string `json:"user"`
		Text        string `json:"text"`
		TS          string `json:"ts"`
		ThreadTS    string `json:"thread_ts"`
		BotID       string `json:"bot_id"`
		ChannelType string `json:"channel_type"`
	} `json:"event"`
	TeamID string `json:"team_id"`
}

func parseSlackTeamDeskEvent(body []byte) (SlackTeamDeskEvent, bool, error) {
	var payload slackEventEnvelope
	if err := json.Unmarshal(body, &payload); err != nil {
		return SlackTeamDeskEvent{}, false, err
	}
	if payload.Event.BotID != "" || payload.Event.Subtype == "bot_message" {
		return SlackTeamDeskEvent{}, false, nil
	}
	if payload.Event.Type != "app_mention" && payload.Event.Type != "message" {
		return SlackTeamDeskEvent{}, false, nil
	}
	text := strings.TrimSpace(payload.Event.Text)
	if payload.Event.Type == "message" && !directedAtScopeCat(text) {
		return SlackTeamDeskEvent{}, false, nil
	}
	return SlackTeamDeskEvent{
		TeamID:    payload.TeamID,
		ChannelID: payload.Event.Channel,
		ThreadTS:  payload.Event.ThreadTS,
		MessageTS: payload.Event.TS,
		UserID:    payload.Event.User,
		Text:      text,
	}, true, nil
}

func directedAtScopeCat(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	return strings.Contains(lower, "scope cat") || strings.Contains(lower, "agent pipeline")
}

func (s *SlackHTTPServer) verifiedBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Method != http.MethodPost && r.URL.Path != "/healthz" {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "read request body"})
		return nil, false
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	if err := VerifySlackSignature(r.Header, body, s.SigningSecret, now, s.ReplayWindow); err != nil {
		writeJSON(w, http.StatusUnauthorized, slackError(err))
		return nil, false
	}
	return body, true
}

var slackCommandIssue = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([0-9]+)(?:\s+(.*))?$`)

func intakeRequestFromSlackCommand(values url.Values) (IntakeRequest, error) {
	text := strings.TrimSpace(values.Get("text"))
	matches := slackCommandIssue.FindStringSubmatch(text)
	if len(matches) == 0 {
		return IntakeRequest{}, fmt.Errorf("slack command: text must be owner/repo#number optional title")
	}
	number, _ := strconv.Atoi(matches[2])
	title := strings.TrimSpace(matches[3])
	if title == "" {
		title = fmt.Sprintf("Slack intake for %s#%d", matches[1], number)
	}
	appKey := strings.TrimSpace(values.Get("app"))
	if appKey == "" {
		appKey = strings.TrimSpace(values.Get("workspace"))
	}
	return IntakeRequest{
		Event:          IntakeRequestEvent,
		SchemaVersion:  IntakeSchemaVersion,
		IdempotencyKey: fmt.Sprintf("slack:%s:%s", strings.TrimSpace(values.Get("trigger_id")), text),
		Source: IntakeSource{
			Repo:        matches[1],
			IssueNumber: number,
			IssueURL:    fmt.Sprintf("https://github.com/%s/issues/%d", matches[1], number),
			Title:       title,
			Author:      strings.TrimSpace(values.Get("user_id")),
		},
		WorkspaceHint: appKey,
		RoutingHints:  IntakeRoutingHints{AppKey: appKey},
		Enrichment:    IntakeEnrichment{Status: "slack_submitted"},
	}, nil
}

func statusForCommandError(err error) int {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "not allowed"), strings.Contains(msg, "unmapped Slack user"), strings.Contains(msg, "auth:"):
		return http.StatusForbidden
	case strings.Contains(msg, "not found"):
		return http.StatusNotFound
	case strings.Contains(msg, "stale state version"):
		return http.StatusConflict
	default:
		return http.StatusBadRequest
	}
}

func slackCommandResponse(status, message string, result any) map[string]any {
	if status == "duplicate" {
		return map[string]any{"ok": true, "duplicate": true, "text": "already handled", "result": result}
	}
	return map[string]any{"ok": true, "text": firstNonEmptyIntake(message, "handled"), "result": result}
}

func slackError(err error) map[string]any {
	return map[string]any{"ok": false, "error": err.Error()}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
