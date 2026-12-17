package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	llmfactory "github.com/Mundo-Dolphins/local-newsroom/internal/llm/factory"
	"github.com/spf13/cobra"
)

// defaultModel is the default model identifier used in the pipeline.
const defaultModel = "v0.4"

// appConfig is the resolved application configuration for this process.
//
// It is populated (in rootCmd's PersistentPreRunE) from the config file (if
// one was found or requested), environment variables, and built-in defaults.
// Every setting resolves with the deterministic precedence chain:
//
//	CLI flags > environment variables > config file > built-in defaults
var appConfig = config.New(nil, "")

// configPathFlag holds the --config persistent flag value.
var configPathFlag string

// loadAppConfig (re)builds appConfig.
//
// When the --config flag is set, exactly that file is loaded and a missing
// file is an error. Otherwise the standard lookup locations are searched and
// an absent file simply means "environment variables + built-in defaults".
func loadAppConfig() error {
	var (
		f    *config.File
		path string
		err  error
	)
	if configPathFlag != "" {
		f, err = config.Load(configPathFlag)
		path = configPathFlag
	} else {
		f, path, err = config.FindAndLoad()
	}
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	appConfig = config.New(f, path)
	if path != "" {
		fmt.Fprintf(os.Stderr, "[newsroom] Config file: %s\n", path)
	}
	return nil
}

// flagOverride returns the (value, changed) override for the named flag on
// cmd. Only a user-provided, non-empty flag participates in precedence
// resolution; an unprovided (or explicitly empty) flag falls through to the
// environment, config file, and built-in default layers.
func flagOverride(cmd *cobra.Command, name string) config.Override {
	f := cmd.Flags().Lookup(name)
	if f == nil {
		return config.Override{}
	}
	return config.FromFlag(f.Value.String(), f.Changed)
}

// buildLLMClient builds an LLM client from the full precedence chain
// (--llm-* flags > OMLX_* environment variables > config file > built-in
// defaults) instead of from flags and environment only.
//
// The error messages keep the historical "LLM base URL required" /
// "LLM model required" prefixes.
func buildLLMClient(cmd *cobra.Command) (llm.Client, error) {
	settings, err := resolveLLMSettings(cmd)
	if err != nil {
		return nil, err
	}
	return llmfactory.Build(settings)
}

// resolveLLMSettings resolves the model layer through the full precedence
// chain and describes it in the shape the factory takes.
//
// It is separate from buildLLMClient because some commands do not build the
// client themselves: `newsroom research` hands the resolved endpoint settings
// to the workflow, which builds the client internally. Resolving in one place
// and building in another is what keeps the two from disagreeing about what a
// configured rotation means.
func resolveLLMSettings(cmd *cobra.Command) (llmfactory.Settings, error) {
	overrides := map[string]config.Override{
		config.SettingLLMBaseURL: flagOverride(cmd, "llm-base-url"),
		config.SettingLLMModel:   flagOverride(cmd, "llm-model"),
		config.SettingLLMAPIKey:  flagOverride(cmd, "llm-api-key"),
		config.SettingLLMTimeout: flagOverride(cmd, "llm-timeout"),
	}

	rotation, err := appConfig.LLMRotation(overrides)
	if err != nil {
		return llmfactory.Settings{}, err
	}

	settings := llmfactory.Settings{
		Park:      rotation.Park,
		ParkAfter: rotation.ParkAfter,
		Logf:      func(format string, args ...any) { fmt.Fprintf(os.Stderr, format, args...) },
	}
	for _, e := range rotation.Endpoints {
		settings.Providers = append(settings.Providers, llm.Provider{
			Name:                   e.Name,
			BaseURL:                e.BaseURL,
			Model:                  e.Model,
			APIKey:                 e.APIKey,
			Timeout:                e.Timeout,
			Quota429MeansExhausted: e.Quota429MeansExhausted,
		})
	}

	if !settings.Configured() {
		return settings, errors.New("LLM base URL required: set --llm-base-url, OMLX_BASE_URL, or llm.base_url in the config file")
	}
	if settings.Providers[0].Model == "" {
		return settings, errors.New("LLM model required: set --llm-model, OMLX_MODEL, or llm.model in the config file")
	}
	return settings, nil
}

// log writes a log message if the verbosity level is sufficient.
func log(verbosity int, level int, format string, args ...interface{}) {
	if level <= verbosity {
		fmt.Fprintf(os.Stderr, "[newsroom] "+format+"\n", args...)
	}
}
