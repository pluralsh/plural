package v1

import (
	"context"
	"fmt"
	"path"
	"strings"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/tool/artifacts"

	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/deployment-operator/internal/helpers"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/prebake"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/log"
)

const (
	// systemPromptTemplateDir is a path relative to the tool's current work dir
	// where the system prompt/context template files are stored.
	systemPromptTemplateDir = "system"

	// systemPromptAnalyzeTemplateFile represents the filename for the analyze
	// markdown template located in the system directory.
	systemPromptAnalyzeTemplateFile = "analyze.md.tmpl"

	// systemPromptWriteTemplateFile represents the filename for the write
	// markdown template located in the system directory.
	systemPromptWriteTemplateFile = "write.md.tmpl"

	systemPromptReviewTemplateFile  = "review.md.tmpl"
	systemPromptBabysitTemplateFile = "babysit.md.tmpl"
)

// ConfigureSystemPrompt prepares system prompt/context files for the provider and puts them in the required directory
// for the agent CLI to read during the run.
func (in *DefaultTool) ConfigureSystemPrompt(runtime console.AgentRuntimeType) error {
	templateFile := systemPromptTemplateDir

	switch in.Config.Run.Mode {
	case console.AgentRunModeAnalyze:
		templateFile = path.Join(templateFile, systemPromptAnalyzeTemplateFile)
	case console.AgentRunModeWrite:
		templateFile = path.Join(templateFile, systemPromptWriteTemplateFile)
	case console.AgentRunModeReview:
		templateFile = path.Join(templateFile, systemPromptReviewTemplateFile)
	}

	return in.configureSystemPrompt(runtime, templateFile)
}

func (in *DefaultTool) ConfigureSystemPromptForBabysitRun(runtime console.AgentRuntimeType) error {
	return in.configureSystemPrompt(runtime, path.Join(systemPromptTemplateDir, systemPromptBabysitTemplateFile))
}

func (in *DefaultTool) configureSystemPrompt(runtime console.AgentRuntimeType, templateFile string) error {
	providerDir := ""
	switch runtime {
	case console.AgentRuntimeTypeClaude:
		providerDir = ".claude/prompts"
	case console.AgentRuntimeTypeGemini:
		providerDir = ".gemini"
	case console.AgentRuntimeTypeOpencode:
		providerDir = ".opencode/prompts"
	case console.AgentRuntimeTypeCodex:
		providerDir = ".codex"
	case console.AgentRuntimeTypePi:
		providerDir = ".pi/agent"
	}

	outputFile := path.Join(in.Config.WorkDir, providerDir, SystemPromptFile)
	content, err := systemPromptTemplate(templateFile, in.systemPromptInput())
	if err != nil {
		return err
	}

	if err = helpers.File().Create(outputFile, content, 0644); err != nil {
		return fmt.Errorf("failed configuring %s system prompt/context file %q: %w", runtime, outputFile, err)
	}

	klog.V(log.LogLevelExtended).InfoS("system prompt/context file configured", "output", outputFile)
	return nil
}

func (in *DefaultTool) systemPromptInput() *SystemPromptTemplateInput {
	branch := ""
	if in.Config.Run.Branch != nil {
		branch = *in.Config.Run.Branch
	}

	// On session-restored follow-ups the archive already carries prior history;
	// omit "Original task" so the system prompt does not restate (and possibly
	// re-prioritize) the previous objective over the new user turn.
	prompt := in.Config.Run.Prompt
	if in.Config.ResumeFollowup {
		prompt = ""
	}

	return &SystemPromptTemplateInput{
		Mode:                 in.Config.Run.Mode,
		ReviewDepth:          in.Config.Run.ReviewDepth,
		BrowserEnabled:       in.Config.Run.BrowserEnabled,
		DindEnabled:          in.Config.Run.DindEnabled,
		MemoryEnabled:        in.Config.Run.MemoryEnabled,
		WorkDir:              in.Config.WorkDir,
		RepositoryDir:        in.Config.RepositoryDir,
		Prompt:               prompt,
		Branch:               branch,
		PRURL:                in.Config.Run.PRURL,
		Followup:             in.Config.Run.Followup,
		PrebakedRepositories: prebakedRepositories(in.Config.Run.Repository),
	}
}

func prebakedRepositories(assignedURL string) []PrebakedRepository {
	repos, err := prebake.List()
	if err != nil {
		klog.ErrorS(err, "failed to load repository prebake manifest")
		return nil
	}
	return extraPrebakedRepositories(repos, assignedURL)
}

func extraPrebakedRepositories(repos []prebake.Repository, assignedURL string) []PrebakedRepository {
	if len(repos) == 0 {
		return nil
	}

	assigned := prebake.NormalizeGitURL(assignedURL)
	out := make([]PrebakedRepository, 0, len(repos))
	for _, repo := range repos {
		if assigned != "" && strings.EqualFold(prebake.NormalizeGitURL(repo.URL), assigned) {
			continue
		}
		out = append(out, PrebakedRepository{URL: repo.URL, Dir: repo.Dir})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (in *DefaultTool) BuildUploadArtifacts(ctx context.Context, opts artifacts.BuildArtifactsOptions) (*artifacts.UploadArtifacts, error) {
	return artifacts.NewUploadArtifactBuilder(artifacts.Config{
		WorkDir:       in.Config.WorkDir,
		RepositoryDir: in.Config.RepositoryDir,
		Run:           in.Config.Run,
	}).Build(ctx, opts)
}
