package slack

import pipeline "github.com/teslashibe/agent-pipeline-go"

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type SlackHTTPServer struct {
	SigningSecret    string
	ReplayWindow     time.Duration
	Intake           pipeline.SlackIntakeAdapter
	Pipeline         pipeline.SlackPipelineAdapter
	IntakeService    *pipeline.IntakeService
	TeamDesk         *slackTeamDeskService
	Dedupe           *slackEventDedupe
	DiscoveryThreads *slackDiscoveryThreadRegistry
	Logger           *slog.Logger
	StartWorker      func(context.Context, string, bool) error
	Now              func() time.Time
}

func NewSlackHTTPServerFromConfig(cfg pipeline.SlackServerConfig, gh interface {
	pipeline.HandoffGitHubClient
	pipeline.ScopedTicketGitHubClient
	pipeline.IssueDiscoveryGitHubReader
}) (*SlackHTTPServer, error) {
	if err := cfg.ValidateRuntime(); err != nil {
		return nil, err
	}
	intakeStore := pipeline.NewIntakeDiskStore()
	if err := intakeStore.EnsureDir(); err != nil {
		return nil, err
	}
	pipelineStore := pipeline.NewDiskStore()
	if err := pipelineStore.EnsureDir(); err != nil {
		return nil, err
	}
	workspaces, err := pipeline.LoadWorkspaceRegistry(cfg.WorkspaceRegistryPath)
	if err != nil {
		return nil, err
	}
	slackClient := pipeline.SlackWebClient{
		BotToken:     cfg.BotToken,
		PublicURL:    cfg.PublicURL,
		Presentation: cfg.Presentation,
	}
	identity := pipeline.NewSlackIdentityMapper(cfg.IdentityMappings)
	starter := pipeline.PipelineStarterFunc(func(ctx context.Context, pcfg pipeline.PipelineConfig) (string, error) {
		pcfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", pcfg.Provider, pcfg.IssueNumber, time.Now().UnixNano())
		if err := pipelineStore.EnsureDir(); err != nil {
			return "", err
		}
		if err := pipelineStore.WriteConfig(pcfg.PipelineID, pcfg); err != nil {
			return "", err
		}
		if err := pipeline.StartWorker(context.Background(), pcfg.PipelineID, false, pipeline.WorkerStarterConfig{WorkerBin: cfg.WorkerBin}); err != nil {
			return "", err
		}
		return pcfg.PipelineID, nil
	})
	scoped := &pipeline.ScopedTicketService{GitHub: gh, Store: intakeStore}
	handoff := &pipeline.HandoffService{
		GitHub:       gh,
		Slack:        slackClient,
		Store:        intakeStore,
		Workspaces:   workspaces,
		Starter:      starter,
		Presentation: cfg.Presentation,
	}
	input := pipeline.HandoffInput{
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
		Intake: pipeline.SlackIntakeAdapter{
			Store:        intakeStore,
			Identity:     identity,
			ScopedTicket: scoped,
			Handoff:      handoff,
			HandoffInput: input,
		},
		Pipeline: pipeline.SlackPipelineAdapter{Store: pipelineStore, Identity: identity},
		IntakeService: &pipeline.IntakeService{
			Store:      intakeStore,
			Workspaces: workspaces,
			Slack:      slackClient,
		},
		TeamDesk: &slackTeamDeskService{
			Channels: cfg.TeamDeskChannels,
			Discovery: pipeline.IssueDiscoveryService{
				GitHub:        gh,
				Workspaces:    workspaces,
				IntakeStore:   intakeStore,
				PipelineStore: pipelineStore,
				Labels:        []string{pipeline.DefaultIntakeReadyLabel, pipeline.ScopedTicketLabel, pipeline.ReadyForDevLabel, "agent:blocked", "agent:running", "needs-review"},
			},
			Intake: &pipeline.IntakeService{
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
		Dedupe:           newSlackEventDedupe(2048, 10*time.Minute),
		DiscoveryThreads: newSlackDiscoveryThreadRegistryAt(intakeStore.Dir(), 24*time.Hour),
		StartWorker: func(ctx context.Context, id string, resume bool) error {
			return pipeline.StartWorker(context.Background(), id, resume, pipeline.WorkerStarterConfig{WorkerBin: cfg.WorkerBin})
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
		route, err := s.routeSlackTeamDeskEvent(body)
		if err != nil {
			slackLogError(r.Context(), s.Logger, "slack event route failed", slog.String("error", err.Error()))
			writeJSON(w, http.StatusBadRequest, slackError(err))
			return
		}
		s.logSlackEventRoute(r.Context(), route)
		if route.Handled {
			result, err := s.TeamDesk.Handle(r.Context(), route.Event)
			if result.Intent == "discover" && s.DiscoveryThreads != nil {
				s.DiscoveryThreads.Remember(pipeline.SlackThreadRef{
					TeamID:    route.Event.TeamID,
					ChannelID: route.Event.ChannelID,
					ParentTS:  firstNonEmpty(route.Event.ThreadTS, route.Event.MessageTS),
					ThreadTS:  firstNonEmpty(route.Event.ThreadTS, route.Event.MessageTS),
				})
			}
			if err != nil {
				slackLogError(r.Context(), s.Logger, "slack event handling failed",
					slog.String("event_id", route.EventID),
					slog.String("event_type", route.EventType),
					slog.String("channel", route.Event.ChannelID),
					slog.String("ts", route.Event.MessageTS),
					slog.String("thread_ts", route.Event.ThreadTS),
					slog.String("intent", route.Intent),
					slog.String("error", err.Error()),
				)
				writeJSON(w, statusForCommandError(err), slackError(err))
				return
			}
			s.logSlackTeamDeskResult(r.Context(), route, result)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *SlackHTTPServer) handleInteractivity(w http.ResponseWriter, r *http.Request) {
	body, ok := s.verifiedBody(w, r)
	if !ok {
		return
	}
	interaction, err := pipeline.ParseSlackInteraction(body)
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
	actor, mapped := s.Intake.Identity.Resolve(values.Get("user_id"))
	if !mapped || actor.GitHubLogin == "" {
		http.Error(w, "unauthorized Slack user", http.StatusForbidden)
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
	EventID   string `json:"event_id"`
	EventTime int64  `json:"event_time"`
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

type slackEventRoute struct {
	EventID      string
	EventType    string
	DedupeResult string
	Intent       string
	Reason       string
	Handled      bool
	Event        slackTeamDeskEvent
}

func parseSlackTeamDeskEvent(body []byte) (slackTeamDeskEvent, bool, error) {
	route, err := (&SlackHTTPServer{}).routeSlackTeamDeskEvent(body)
	if err != nil {
		return slackTeamDeskEvent{}, false, err
	}
	return route.Event, route.Handled, nil
}

func (s *SlackHTTPServer) routeSlackTeamDeskEvent(body []byte) (slackEventRoute, error) {
	var payload slackEventEnvelope
	if err := json.Unmarshal(body, &payload); err != nil {
		return slackEventRoute{}, err
	}
	route := slackEventRoute{
		EventID:   strings.TrimSpace(payload.EventID),
		EventType: strings.TrimSpace(payload.Event.Type),
	}
	event := slackTeamDeskEvent{
		TeamID:    payload.TeamID,
		ChannelID: payload.Event.Channel,
		ThreadTS:  payload.Event.ThreadTS,
		MessageTS: payload.Event.TS,
		UserID:    payload.Event.User,
		Text:      strings.TrimSpace(payload.Event.Text),
	}
	route.Event = event
	route.DedupeResult = "new"
	if payload.Event.BotID != "" || payload.Event.Subtype == "bot_message" {
		route.Reason = "bot_message"
		return route, nil
	}
	if payload.Event.Type != "app_mention" && payload.Event.Type != "message" {
		route.Reason = "unsupported_event_type"
		return route, nil
	}
	text := strings.TrimSpace(payload.Event.Text)
	intent := classifyTeamDeskIntent(stripSlackMentions(text))
	route.Intent = intent
	directed := directedAtScopeCat(text) || containsSlackUserMention(text)
	inAgentThread := s.isAgentPipelineThread(event)
	if payload.Event.Type == "message" && !directed && !inAgentThread {
		route.Reason = "ignored_chatter"
		return route, nil
	}
	if payload.Event.Type == "message" && !directed && intent != "start" && intent != "diagnostics" {
		route.Reason = "ignored_thread_reply"
		return route, nil
	}
	fallback := slackEventFallbackDedupeKey(payload)
	if s.dedupe().Seen(route.EventID, fallback) {
		route.DedupeResult = "duplicate"
		route.Reason = "deduped"
		return route, nil
	}
	route.Handled = true
	route.Reason = "handled"
	return route, nil
}

func (s *SlackHTTPServer) dedupe() *slackEventDedupe {
	if s.Dedupe == nil {
		s.Dedupe = newSlackEventDedupe(2048, 10*time.Minute)
	}
	return s.Dedupe
}

func slackEventFallbackDedupeKey(payload slackEventEnvelope) string {
	text := strings.ToLower(strings.Join(strings.Fields(stripSlackMentions(payload.Event.Text)), " "))
	thread := firstNonEmpty(payload.Event.ThreadTS, payload.Event.TS)
	return strings.Join([]string{
		strings.TrimSpace(payload.TeamID),
		strings.TrimSpace(payload.Event.Channel),
		strings.TrimSpace(payload.Event.TS),
		strings.TrimSpace(thread),
		strings.TrimSpace(payload.Event.User),
		text,
	}, "|")
}

func (s *SlackHTTPServer) isAgentPipelineThread(event slackTeamDeskEvent) bool {
	threadTS := firstNonEmpty(event.ThreadTS, event.MessageTS)
	if s.DiscoveryThreads != nil && s.DiscoveryThreads.Contains(event.TeamID, event.ChannelID, threadTS) {
		return true
	}
	if s.TeamDesk == nil || s.TeamDesk.Intake == nil || s.TeamDesk.Intake.Store == nil {
		return false
	}
	for _, state := range s.TeamDesk.Intake.Store.ListStates() {
		if state == nil {
			continue
		}
		if slackThreadMatches(state.Slack, event.TeamID, event.ChannelID, threadTS) {
			return true
		}
	}
	return false
}

func slackThreadMatches(thread pipeline.SlackThreadRef, teamID, channelID, threadTS string) bool {
	if strings.TrimSpace(thread.ChannelID) == "" || strings.TrimSpace(channelID) == "" {
		return false
	}
	if thread.ChannelID != channelID {
		return false
	}
	if thread.TeamID != "" && teamID != "" && thread.TeamID != teamID {
		return false
	}
	want := firstNonEmpty(thread.ThreadTS, thread.ParentTS)
	return want != "" && want == threadTS
}

func (s *SlackHTTPServer) logSlackEventRoute(ctx context.Context, route slackEventRoute) {
	slackLogInfo(ctx, s.Logger, "slack event routed",
		slog.String("event_id", route.EventID),
		slog.String("event_type", route.EventType),
		slog.String("channel", route.Event.ChannelID),
		slog.String("ts", route.Event.MessageTS),
		slog.String("thread_ts", route.Event.ThreadTS),
		slog.String("dedupe_result", route.DedupeResult),
		slog.String("intent", route.Intent),
		slog.String("route_result", route.Reason),
	)
}

func (s *SlackHTTPServer) logSlackTeamDeskResult(ctx context.Context, route slackEventRoute, result slackTeamDeskResult) {
	var selections []string
	for _, c := range append(append(append([]pipeline.IssueCandidate{}, result.Launched...), result.Started...), result.Resumed...) {
		selections = append(selections, fmt.Sprintf("%s#%d", c.Repo, c.Number))
	}
	var pipelineIDs []string
	if s.TeamDesk != nil && s.TeamDesk.Intake != nil && s.TeamDesk.Intake.Store != nil {
		for _, c := range result.Launched {
			if st, ok := s.TeamDesk.Intake.Store.FindBySource(c.Repo, c.Number); ok {
				for _, record := range st.Handoffs {
					if record.PipelineID != "" {
						pipelineIDs = append(pipelineIDs, record.PipelineID)
					}
				}
			}
		}
	}
	slackLogInfo(ctx, s.Logger, "slack team desk handled",
		slog.String("event_id", route.EventID),
		slog.String("event_type", route.EventType),
		slog.String("channel", route.Event.ChannelID),
		slog.String("ts", route.Event.MessageTS),
		slog.String("thread_ts", route.Event.ThreadTS),
		slog.String("intent", result.Intent),
		slog.String("issue_selection", strings.Join(selections, ",")),
		slog.String("handoff_result", fmt.Sprintf("started=%d resumed=%d launched=%d errors=%d", len(result.Started), len(result.Resumed), len(result.Launched), len(result.Errors))),
		slog.String("pipeline_id", strings.Join(pipelineIDs, ",")),
	)
}

func directedAtScopeCat(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	return strings.Contains(lower, "scope cat") || strings.Contains(lower, "agent pipeline")
}

func containsSlackUserMention(text string) bool {
	return strings.Contains(text, "<@")
}

func (s *SlackHTTPServer) verifiedBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Method != http.MethodPost && r.URL.Path != "/healthz" {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "method not allowed"})
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "read request body"})
		return nil, false
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	if err := verifySlackSignature(r.Header, body, s.SigningSecret, now, s.ReplayWindow); err != nil {
		writeJSON(w, http.StatusUnauthorized, slackError(err))
		return nil, false
	}
	return body, true
}

var slackCommandIssue = regexp.MustCompile(`^([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#([0-9]+)(?:\s+(.*))?$`)

func intakeRequestFromSlackCommand(values url.Values) (pipeline.IntakeRequest, error) {
	text := strings.TrimSpace(values.Get("text"))
	matches := slackCommandIssue.FindStringSubmatch(text)
	if len(matches) == 0 {
		return pipeline.IntakeRequest{}, fmt.Errorf("slack command: text must be owner/repo#number optional title")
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
	return pipeline.IntakeRequest{
		Event:          pipeline.IntakeRequestEvent,
		SchemaVersion:  pipeline.IntakeSchemaVersion,
		IdempotencyKey: fmt.Sprintf("slack:%s:%s", strings.TrimSpace(values.Get("trigger_id")), text),
		Source: pipeline.IntakeSource{
			Repo:        matches[1],
			IssueNumber: number,
			IssueURL:    fmt.Sprintf("https://github.com/%s/issues/%d", matches[1], number),
			Title:       title,
			Author:      strings.TrimSpace(values.Get("user_id")),
		},
		WorkspaceHint: appKey,
		RoutingHints:  pipeline.IntakeRoutingHints{AppKey: appKey},
		Enrichment:    pipeline.IntakeEnrichment{Status: "slack_submitted"},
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
	return map[string]any{"ok": true, "text": firstNonEmpty(message, "handled"), "result": result}
}

func slackError(err error) map[string]any {
	return map[string]any{"ok": false, "error": err.Error()}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
