package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/editorial"
	notifyfactory "github.com/Mundo-Dolphins/local-newsroom/internal/notify/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/orchestrator"
	"github.com/Mundo-Dolphins/local-newsroom/internal/profiles"
	"github.com/Mundo-Dolphins/local-newsroom/internal/recipes"
	"github.com/Mundo-Dolphins/local-newsroom/internal/resume"
	"github.com/Mundo-Dolphins/local-newsroom/internal/review"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search/factory"
	"github.com/Mundo-Dolphins/local-newsroom/internal/searchcheck"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// RunCycleGrace bounds how long a front end waits for an in-flight cycle to
// persist its final state after the session exits.
const RunCycleGrace = 20 * time.Second

// runCycleGrace is the unexported alias used inside the package.
const runCycleGrace = RunCycleGrace

// runClaimGrace bounds how long StartNewRun waits for the run cycle to claim
// and persist the manifest. Claiming is a local directory and file write, so
// this only ever trips on a filesystem that has stopped working.
const runClaimGrace = 30 * time.Second

// App is the Service implementation for the newsroom application: it wires
// the front end to the real run, workspace, orchestrator, resume, and
// configuration services. All pipeline logic lives behind the methods; front
// ends only call them and render the results.
//
// App is UI-agnostic (issue #172): it imports no presentation package, and
// every method returns display-safe DTOs. The TUI, the HTTP API, and any
// future front end share this one implementation.
type App struct {
	cfg           *config.Config
	workspaceRoot string // absolute
	workspaceName string
	overrides     map[string]config.Override
	store         *workspace.Store
	notifier      Notifier

	mu        sync.Mutex
	runCtx    context.Context
	cancelRun context.CancelFunc
	runDone   chan struct{} // closed when the current run cycle reaches its terminal state
	runningID string
}

// Options configures a new App.
type Options struct {
	// Config is the resolved newsroom configuration chain (never nil).
	Config *config.Config

	// WorkspaceRoot is the workspace root directory (resolved to absolute).
	WorkspaceRoot string

	// WorkspaceName is the workspace name ("default" when empty).
	WorkspaceName string

	// Overrides are explicit per-setting overrides (CLI flags); nil when the
	// front end has no flag surface (TUI, HTTP API).
	Overrides map[string]config.Override

	// Notifier reports finished runs to the remote review surface (issue
	// #250). Nil means the surface is off, which is the state of a newsroom
	// that never configured it: the run finishes, no message is sent, and
	// nothing about the run changes.
	Notifier Notifier
}

// New resolves the workspace and opens the store.
func New(opts Options) (*App, error) {
	if opts.Config == nil {
		return nil, fmt.Errorf("app options require a config")
	}
	root, err := filepath.Abs(opts.WorkspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving workspace root: %w", err)
	}
	name := opts.WorkspaceName
	if name == "" {
		name = "default"
	}
	ws := run.Workspace{Name: name, Path: root}
	if err := ws.Validate(); err != nil {
		return nil, fmt.Errorf("invalid workspace name %q: %w", name, err)
	}
	store, err := workspace.NewStoreWithSanitizer(root, run.NewSanitizer(opts.Config.SecretValues(opts.Overrides)...))
	if err != nil {
		return nil, fmt.Errorf("opening workspace: %w", err)
	}
	notifier := opts.Notifier
	if notifier == nil {
		// Built here rather than by each front end: a run started from the TUI
		// and a run started over HTTP finish in the same workspace, and the
		// operator asked for one message per finished run, not one per front
		// end that remembered to send it. A newsroom that never turned the
		// surface on gets no notifier and no error.
		built, err := notifyfactory.FromConfig(opts.Config, opts.Overrides)
		if err != nil {
			if !errors.Is(err, notifyfactory.ErrDisabled) && !errors.Is(err, notifyfactory.ErrIncomplete) {
				return nil, fmt.Errorf("building the review surface: %w", err)
			}
		} else {
			notifier = built
		}
	}
	return &App{
		cfg:           opts.Config,
		workspaceRoot: root,
		workspaceName: name,
		overrides:     opts.Overrides,
		store:         store,
		notifier:      notifier,
	}, nil
}

// Store exposes the workspace store to front-end layers that build on the
// same run (e.g. the TUI publication screen).
func (a *App) Store() *workspace.Store { return a.store }

// Config exposes the resolved configuration chain (never the secrets).
func (a *App) Config() *config.Config { return a.cfg }

// Notifier returns the review surface this session reports finished runs to,
// or nil when the surface is off.
//
// It is exposed so the HTTP host can mount the callback route only when there
// is a surface to answer for (issue #250). The notifier itself never leaves
// the process through this: it is a client, not a value to serialise.
func (a *App) Notifier() Notifier { return a.notifier }

// get resolves one setting against the app's flag overrides (the same
// merge the planning layer applies, so Info() sees what a run would see).
func (a *App) get(name string) (string, bool, error) {
	if ov, ok := a.overrides[name]; ok {
		return ov.Value, true, nil
	}
	return a.cfg.GetString(name, config.Override{})
}

// Info implements Service.
func (a *App) Info() (Info, error) {
	info := Info{WorkspaceRoot: a.workspaceRoot}
	if v, _, err := a.get(config.SettingLLMBaseURL); err == nil {
		info.LLMBaseURL = v
	}
	if v, _, err := a.get(config.SettingLLMModel); err == nil {
		info.LLMModel = v
	}
	info.LLMConfigured = info.LLMBaseURL != "" && info.LLMModel != ""
	// Search provider selection (v0.10, issue #184): resolve the selected
	// backend first, then ask *that* backend whether it is configured. A
	// configuration that only sets search.base_url resolves provider
	// "searxng" and reports exactly what it reported before.
	searchSettings := factory.Settings{}
	if v, _, err := a.get(config.SettingSearchProvider); err == nil {
		searchSettings.Provider = v
	}
	if v, _, err := a.get(config.SettingSearchProviders); err == nil {
		searchSettings.Providers = config.SplitProviders(v)
	}
	if v, _, err := a.get(config.SettingSearchBaseURL); err == nil {
		searchSettings.SearxNG.BaseURL = v
	}
	if v, _, err := a.get(config.SettingSearchScrappingURL); err == nil {
		searchSettings.ScrappingService.BaseURL = v
	}
	// The hosted backends (v0.10, issue #191) are configured by credential
	// rather than endpoint: both publish a default host, so the key is what
	// makes them usable.
	if v, _, err := a.get(config.SettingSearchBraveAPIKey); err == nil {
		searchSettings.Brave.APIKey = v
	}
	if v, _, err := a.get(config.SettingSearchMojeekAPIKey); err == nil {
		searchSettings.Mojeek.APIKey = v
	}
	info.SearchProvider = searchSettings.EffectiveProvider()
	info.SearchProviders = searchSettings.EffectiveProviders()
	// A chain holding a billable backend says so here, once, rather than at
	// each front end (v0.10, issue #191): the question "will this run cost
	// anything?" is a property of the resolved chain, not of a display.
	for _, name := range info.SearchProviders {
		if search.IsPaid(name) {
			info.SearchPaid = true
			break
		}
	}
	info.SearchBaseURL = searchSettings.BaseURL()
	info.SearchConfigured = searchSettings.Configured()
	// The last check (v0.10, issue #188) is read from the workspace state the
	// CLI writes. No record is the normal case for a workspace that has never
	// been checked, so an unreadable state file is ignored rather than
	// surfaced: the environment panel degrades to "never checked".
	if rec, ok, err := searchcheck.Load(a.store); err == nil && ok {
		status := ""
		if summary, found := rec.For(info.SearchProvider); found {
			status = string(summary.Status)
		}
		info.SearchCheck = &SearchCheckInfo{
			CheckedAt: rec.CheckedAt,
			Provider:  rec.Provider,
			Status:    status,
			OK:        rec.OK(),
		}
	}
	if v, _, err := a.get(config.SettingOutputFormat); err == nil {
		info.OutputFormat = v
	}
	if v, source, err := a.cfg.Resolve(config.SettingProfilesName, config.Override{}); err == nil && source != "default" && source != "" {
		info.ProfilesDefault = v
	}

	// Profiles come from the editorial bundle when a publication is
	// selected (issue #172): the bundle's profile layer (common/ and
	// authors/) is what a run actually loads, so that — not profiles.root —
	// is what the UI must list, and the preset's own profile reference is
	// the preselection. Listing failures are non-fatal: the UI simply
	// offers no profiles (the run itself reports the configuration error).
	publication, _, _ := a.get(config.SettingEditorialPublication)
	bundleRoot, _, _ := a.get(config.SettingEditorialBundle)
	if publication != "" && strings.TrimSpace(bundleRoot) != "" {
		profs, err := listProfiles(bundleRoot)
		if err == nil {
			info.Profiles = profs
		}
		if loader, err := editorial.NewLoader(editorial.Config{Root: bundleRoot}); err == nil {
			if preset, err := loader.LoadPreset(publication); err == nil {
				info.ProfilePreset = preset.Profile
			}
		}
		return a.withRecipes(info), nil
	}

	profilesRoot, _, _ := a.get(config.SettingProfilesRoot)
	if profilesRoot != "" {
		profs, err := listProfiles(profilesRoot)
		if err != nil {
			return info, fmt.Errorf("listing profiles: %w", err)
		}
		info.Profiles = profs
	}
	return a.withRecipes(info), nil
}

// withRecipes attaches the recipe options (with their declared input
// schema) to the info. Listing failures are non-fatal (the UI simply offers
// no recipes).
func (a *App) withRecipes(info Info) Info {
	info.Recipes = a.recipeOptions()
	return info
}

// recipeOptions lists the editorial recipes (v0.6) available to a run form:
// the bundle root when a publication is configured, otherwise the profiles
// root. Each option carries the recipe's declared input schema so a front
// end can render the run form without a second lookup (issue #172).
func (a *App) recipeOptions() []RecipeOption {
	publication, _, _ := a.get(config.SettingEditorialPublication)
	root := ""
	if publication != "" {
		if v, _, err := a.get(config.SettingEditorialBundle); err == nil {
			root = v
		}
	}
	if root == "" {
		if v, _, err := a.get(config.SettingProfilesRoot); err == nil {
			root = v
		}
	}
	root = strings.TrimSpace(root)
	if root == "" {
		return nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil
	}
	author := ""
	if v, source, err := a.cfg.Resolve(config.SettingProfilesName, config.Override{}); err == nil && source != "default" && source != "" && !strings.ContainsRune(v, '/') {
		author = v
	}
	loader, err := recipes.NewLoader(abs)
	if err != nil {
		return nil
	}
	summaries, err := loader.List(author)
	if err != nil {
		return nil
	}
	out := make([]RecipeOption, 0, len(summaries))
	for _, s := range summaries {
		title := s.Title
		if title == "" {
			title = s.ID
		}
		detail := s.Layer
		if s.OutputFormat != "" {
			detail = s.OutputFormat + " · " + s.Layer
		}
		out = append(out, RecipeOption{ID: s.ID, Title: title, Detail: detail, Inputs: recipeInputOptions(s.Inputs)})
	}
	return out
}

// recipeInputOptions maps declared recipe inputs to the display DTO.
func recipeInputOptions(inputs []recipes.Input) []RecipeInputOption {
	if len(inputs) == 0 {
		return nil
	}
	out := make([]RecipeInputOption, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, RecipeInputOption{
			Name:        in.Name,
			Type:        in.Type,
			Required:    in.Required,
			Default:     in.Default,
			Description: in.Description,
			Choices:     in.Choices,
			Pattern:     in.Pattern,
			Min:         in.Min,
			Max:         in.Max,
			// The UI hints are pass-through: the engine bounds and scans them at
			// load time, and a form decides how (or whether) to show them.
			Label:       in.Label,
			Placeholder: in.Placeholder,
			Example:     in.Example,
			Group:       in.Group,
			Multiline:   in.Multiline,
		})
	}
	return out
}

// listProfiles walks a profile root and returns the selectable profile
// specs: authors directly under the root ("<author>") and, for each
// publication directory, the authors under it ("<publication>/<author>").
//
// The root may be a profiles root or an editorial bundle root: a bundle
// carries its authors directly under authors/, which the same walk covers.
func listProfiles(root string) ([]ProfileOption, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	out := make([]ProfileOption, 0, 8)
	addAuthor := func(spec, detail string) {
		dir := filepath.Join(abs, profiles.AuthorsDir, spec)
		if spec == "" {
			return
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return
		}
		out = append(out, ProfileOption{Spec: spec, Detail: detail})
	}

	rootAuthors, err := os.ReadDir(filepath.Join(abs, profiles.AuthorsDir))
	if err == nil {
		for _, e := range rootAuthors {
			if !e.IsDir() {
				continue
			}
			addAuthor(e.Name(), abs)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Spec < out[j].Spec })

	pubs, err := os.ReadDir(abs)
	if err == nil {
		for _, e := range pubs {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == profiles.AuthorsDir {
				continue
			}
			authors, err := os.ReadDir(filepath.Join(abs, e.Name(), profiles.AuthorsDir))
			if err != nil {
				continue
			}
			for _, au := range authors {
				if !au.IsDir() {
					continue
				}
				out = append(out, ProfileOption{
					Spec:   e.Name() + "/" + au.Name(),
					Detail: filepath.Join(abs, e.Name()),
				})
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Spec < out[j].Spec })
	return out, nil
}

// ListRuns implements Service.
func (a *App) ListRuns(_ context.Context) ([]RunInfo, error) {
	ids, err := a.store.ListRuns()
	if err != nil {
		return nil, err
	}
	infos := make([]RunInfo, 0, len(ids))
	for _, id := range ids {
		m, _, err := a.store.LoadManifest(id)
		if err != nil {
			continue // an unreadable manifest is not shown in the list
		}
		infos = append(infos, a.manifestToInfo(m))
	}
	sort.SliceStable(infos, func(i, j int) bool {
		return infos[i].UpdatedAt.After(infos[j].UpdatedAt)
	})
	return infos, nil
}

// RunDetail implements Service.
func (a *App) RunDetail(_ context.Context, id string) (RunDetail, error) {
	m, _, err := a.store.LoadManifest(run.RunID(id))
	if err != nil {
		return RunDetail{}, err
	}
	return a.manifestToDetail(m)
}

// StartNewRun implements Service. It claims the run (creating its workspace
// directory and persisting the manifest) and only then returns the ID, so a
// caller that follows the ID immediately — a web client polling the run, say
// — always finds it. Execution of the stages continues in the background.
func (a *App) StartNewRun(ctx context.Context, intent NewRunIntent) (string, error) {
	ws, err := a.workspace()
	if err != nil {
		return "", err
	}
	ri := Intent{
		Topic:            strings.TrimSpace(intent.Topic),
		ProfileSpec:      intent.Profile,
		Format:           strings.TrimSpace(intent.Format),
		Language:         strings.TrimSpace(intent.Language),
		SourceMode:       sourceModeFromString(intent.SourceMode),
		URLs:             intent.URLs,
		FollowUp:         intent.FollowUp,
		Workspace:        ws,
		QualityThreshold: 0,
		RecipeID:         strings.TrimSpace(intent.Recipe),
		RecipeInputs:     intent.RecipeInputs,
		MaterialRef:      strings.TrimSpace(intent.MaterialRef),
	}
	plan, err := a.plan(ctx, ri)
	if err != nil {
		return "", err
	}

	// The claim happens inside the cycle, after the single-in-flight check, so
	// a session that is already busy leaves no half-claimed run behind. The
	// cycle signals once the manifest is on disk and StartNewRun waits for
	// it: that is the difference between "the run exists" and "the run exists
	// and can be read", and the API contract promises the second.
	claimed := make(chan error, 1)
	if err := a.beginCycle(ctx, plan, func() (string, bool, error) {
		if _, err := plan.Store.CreateRun(plan.Manifest); err != nil {
			claimed <- err
			return "", false, err
		}
		close(claimed)
		// The manifest is claimed, so the run starts through the runner's
		// "claimed but never started" path: it reuses the claimed directory
		// and starts the pending manifest like a fresh run.
		res, runErr := plan.Orch.Run(a.runCtx, plan.Manifest, true)
		if res == nil || res.Manifest == nil {
			return "", false, runErr
		}
		return string(res.Manifest.ID), res.Status == run.RunStatusSucceeded, runErr
	}); err != nil {
		return "", err
	}
	select {
	case err := <-claimed:
		if err != nil {
			return "", err
		}
	case <-time.After(runClaimGrace):
		return "", fmt.Errorf("run %s was claimed but not persisted within %s", plan.Manifest.ID, runClaimGrace)
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return string(plan.Manifest.ID), nil
}

// ResumeRun implements Service.
func (a *App) ResumeRun(ctx context.Context, id string) error {
	ws, err := a.workspace()
	if err != nil {
		return err
	}
	// A resume re-loads the profile through the same chain as a new run; no
	// explicit spec is given here (front ends carry no profile flag).
	ri := Intent{
		ResumeID:  run.RunID(id),
		Workspace: ws,
	}
	plan, err := a.plan(ctx, ri)
	if err != nil {
		return err
	}
	return a.beginCycle(ctx, plan, func() (string, bool, error) {
		res, runErr := plan.Orch.ResumeID(a.runCtx, plan.Manifest.ID)
		if res == nil || res.Manifest == nil {
			return "", false, runErr
		}
		return string(res.Manifest.ID), res.Status == run.RunStatusSucceeded, runErr
	})
}

// RetryStage implements Service.
func (a *App) RetryStage(ctx context.Context, id, stage string) error {
	ws, err := a.workspace()
	if err != nil {
		return err
	}
	// A retry re-loads the profile through the same chain as a new run; no
	// explicit spec is given here (front ends carry no profile flag).
	ri := Intent{
		ResumeID:  run.RunID(id),
		Workspace: ws,
	}
	plan, err := a.plan(ctx, ri)
	if err != nil {
		return err
	}
	if !run.StageName(stage).Valid() {
		return fmt.Errorf("unknown stage %q", stage)
	}
	return a.beginCycle(ctx, plan, func() (string, bool, error) {
		res, runErr := resume.RetryStage(a.runCtx, plan.Store, plan.Manifest.ID, run.StageName(stage), plan.Orch.BuildStages(plan.Manifest), resume.Options{})
		if res == nil || res.Manifest == nil {
			return "", false, runErr
		}
		return string(res.Manifest.ID), res.Status == run.RunStatusSucceeded, runErr
	})
}

// workspace returns the run workspace for a new action.
func (a *App) workspace() (run.Workspace, error) {
	ws := run.Workspace{Name: a.workspaceName, Path: a.workspaceRoot}
	if err := ws.Validate(); err != nil {
		return ws, err
	}
	return ws, nil
}

// plan wires the production pipeline through the shared planning layer
// (plan.go): the same PlanRun the `newsroom run` command uses.
func (a *App) plan(ctx context.Context, intent Intent) (*Plan, error) {
	return PlanRun(ctx, a.cfg, intent, a.overrides)
}

// beginCycle starts a run cycle (new run, resume, or retry) as the app's
// single in-flight cycle. The work function runs in a goroutine against a
// fresh cancellable context; runDone closes when it reaches a terminal
// state.
func (a *App) beginCycle(ctx context.Context, plan *Plan, work func() (string, bool, error)) error {
	return a.StartCycle(ctx, string(plan.Manifest.ID), work)
}

// StartCycle runs work as the app's single in-flight cycle, tagged with the
// run ID the front end already knows about (the ID the cycle reports while
// it runs). It is the primitive beginCycle builds on; exported so front-end
// adapters (and tests) can drive cycles without a full plan.
func (a *App) StartCycle(ctx context.Context, id string, work func() (string, bool, error)) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.runningID != "" {
		return &InFlightError{RunID: a.runningID}
	}
	runCtx, cancel := context.WithCancel(ctx)
	a.runCtx = runCtx
	a.cancelRun = cancel
	a.runDone = make(chan struct{})
	a.runningID = id
	go func() {
		defer close(a.runDone)
		defer cancel()
		done, _, _ := work()
		if done == "" {
			done = id
		}
		a.attachReviewBundle(run.RunID(done))
		a.mu.Lock()
		if a.runningID == done || done == "" {
			a.runningID = ""
		}
		a.mu.Unlock()
	}()
	return nil
}

// attachReviewBundle is the front-end-side twin of writeReviewBundle: runs
// started from an app session finish in the same workspace, so they get the
// same review.md. A session owns no terminal, so there is no warning
// channel: a bundle that cannot be built or written is silently skipped (the
// run's own record is untouched, and `newsroom review <id>` can regenerate
// it any time).
func (a *App) attachReviewBundle(id run.RunID) {
	if id == "" {
		return
	}
	m, _, err := a.store.LoadManifest(id)
	if err != nil || m == nil {
		return
	}
	switch m.Status {
	case run.RunStatusSucceeded, run.RunStatusFailed, run.RunStatusCancelled:
	default:
		return
	}
	b, err := review.Build(a.store, m)
	if err != nil {
		return
	}
	_, _ = review.Save(a.store, b)
	// The remote review surface reports the same terminal statuses as the
	// bundle, from the same manifest: a message and a review.md that
	// disagreed about how a run ended would be worse than either alone.
	// Reporting never fails the run, so the error is dropped the same way the
	// bundle write is.
	_ = ReportFinishedRun(context.Background(), a.store, a.notifier, m, nil)
}

// InFlightError reports that the session already owns a run cycle.
//
// An app session keeps exactly one run in flight — the same guarantee the TUI
// gives — so a second start is refused. The error carries the ID of the run
// that is already executing, which is what a front end needs to point the
// operator at it (the HTTP read/lifecycle API returns it as a 409).
type InFlightError struct {
	// RunID is the run currently executing in this session.
	RunID string
}

func (e *InFlightError) Error() string {
	return fmt.Sprintf("a run is already in progress (%s): wait for it to finish or cancel it first", e.RunID)
}

// Cancel implements Service.
func (a *App) Cancel() {
	a.mu.Lock()
	cancel := a.cancelRun
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Done implements Service.
func (a *App) Done() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runDone
}

// InFlight implements Service.
func (a *App) InFlight() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runningID
}

// WaitInFlight cancels the in-flight cycle (if any) and waits for it to
// persist its terminal state, bounded by runCycleGrace. Front ends call it
// on shutdown so a run never dies mid-write.
func (a *App) WaitInFlight() {
	a.mu.Lock()
	cancel, done, id := a.cancelRun, a.runDone, a.runningID
	a.mu.Unlock()
	if id == "" {
		return
	}
	if cancel != nil {
		cancel()
	}
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(runCycleGrace):
		fmt.Fprintf(os.Stderr, "warning: run %s was cancelled but did not finish within %s; its state is persisted in the workspace\n", id, runCycleGrace)
	}
}

// sourceModeFromString maps a front-end source-mode label to the run source
// mode.
func sourceModeFromString(s string) run.SourceMode {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case ModeAuto, "discovered", "":
		return run.SourceModeDiscovered
	case ModeExplicit:
		return run.SourceModeExplicit
	case ModeSupplement:
		return run.SourceModeSupplement
	}
	return run.SourceModeDiscovered
}

// WarningText renders one warning for display (code + message).
func WarningText(w run.Warning) string {
	if w.Code == "" {
		return w.Message
	}
	return w.Code + ": " + w.Message
}

// ErrorText renders one error summary for display (code + message).
func ErrorText(e run.ErrorSummary) string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// ---------------------------------------------------------------------------
// Manifest → DTO mapping (presentation assembly; no pipeline logic)
// ---------------------------------------------------------------------------

// manifestToInfo maps a manifest to the one-line list DTO.
func (a *App) manifestToInfo(m *run.Manifest) RunInfo {
	profile := ""
	if m.Profile != nil {
		profile = m.Profile.ID
	}
	info := RunInfo{
		ID:         string(m.ID),
		Topic:      m.Topic,
		Status:     string(m.Status),
		SourceMode: string(m.SourceMode),
		Profile:    profile,
		Model:      m.Model.Model,
		StartedAt:  m.StartedAt.Time(),
		UpdatedAt:  m.UpdatedAt.Time(),
		Warnings:   len(m.Warnings),
		Errors:     len(m.Errors),
		Artifacts:  len(m.Artifacts),
	}
	if m.Recipe != nil {
		info.Recipe = m.Recipe.ID
	}
	return info
}

// manifestToDetail maps a manifest (and its run directory) to the full
// detail DTO.
func (a *App) manifestToDetail(m *run.Manifest) (RunDetail, error) {
	d := RunDetail{RunInfo: a.manifestToInfo(m)}
	d.Reason = m.Result.Reason
	if m.Result.FailedStage != nil {
		d.FailedStage = string(*m.Result.FailedStage)
	}

	for _, s := range m.Stages {
		si := StageInfo{
			Name:       string(s.Name),
			Status:     string(s.Status),
			SkipReason: s.SkipReason,
			Attempts:   len(s.Attempts),
		}
		if n := len(s.Attempts); n > 0 {
			last := s.Attempts[n-1]
			si.StartedAt = last.StartedAt.Time()
			if last.FinishedAt != nil {
				si.FinishedAt = last.FinishedAt.Time()
			}
			if last.Error != nil {
				si.Error = ErrorText(*last.Error)
			}
		}
		d.Stages = append(d.Stages, si)
	}

	for _, w := range m.Warnings {
		d.Warnings = append(d.Warnings, WarningText(w))
	}
	for _, e := range m.Errors {
		d.Errors = append(d.Errors, ErrorText(e))
	}

	if dir, err := a.store.RunDir(m.ID); err == nil {
		for _, art := range m.Artifacts {
			if art.Path == "" {
				continue
			}
			// The path is the run-relative one: a caller displaying a run
			// (the TUI, the web API) has no use for the workspace's absolute
			// location, and should not learn where the server keeps its files.
			rel := filepath.ToSlash(art.Path)
			ai := ArtifactInfo{Kind: string(art.Kind), Path: rel, Size: -1}
			if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(art.Path))); err == nil {
				ai.Size = st.Size()
			}
			d.Artifacts = append(d.Artifacts, ai)
		}
	}

	// Resumability (read-only assessment of the persisted state).
	if report, err := resume.Analyze(a.store, m.ID); err == nil {
		d.Resumable = report.Resumable
		d.ResumeReason = report.Reason
	} else {
		d.Resumable = false
		d.ResumeReason = err.Error()
	}

	// Summary numbers (stages that were never reached contribute nothing).
	if s, err := orchestrator.BuildSummary(a.store, m); err == nil {
		d.SourcesAttempted = s.SourcesAttempted
		d.SourcesFetched = s.SourcesFetched
		d.Documents = s.DocumentsExtracted
		d.ClaimsTotal = s.ClaimsTotal
		d.ClaimsSupported = s.ClaimsSupported
		d.ClaimsUnresolved = s.ClaimsUnresolved
		d.QualityScore = s.QualityScore
		d.FinalCheck = s.FinalCheck
		d.Findings = s.Findings
		d.Search = s.Search
	}

	// Publication (v0.6): the manifest's summary of the run's publication
	// state (one line in the detail view; the full state has its own
	// screen, opened with p).
	if ps := m.PublicationState; ps != nil {
		d.PublicationStatus = ps.Status
		d.PublicationTargets = ps.Targets
		d.PublicationSucceeded = ps.Succeeded
		d.PublicationFailed = ps.Failed
	}
	return d, nil
}
