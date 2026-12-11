// Package cli contains the Cobra command definitions for the bunn CLI.
package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/Omkar-Ugal/bunn-burrow/cli/helpers"
	"github.com/Omkar-Ugal/bunn-burrow/config"
	"github.com/Omkar-Ugal/bunn-burrow/internal/version"
	"github.com/Omkar-Ugal/bunn-burrow/output"
)

// NewRootCommand creates the root cobra command for the bunn CLI.
func NewRootCommand() *cobra.Command {
	loader := config.NewLoader()

	var (
		format            string
		color             string
		logLevel          string
		logFormat         string
		metricsEnabled    bool
		metricsFile       string
		metricsHTTP       bool
		metricsHTTPAddr   string
		tracingEnabled    bool
		tracingExporter   string
		tracingEndpoint   string
		tracingFile       string
		tracingSampleRate float64
		tracingInsecure   bool
	)

	rootCmd := &cobra.Command{
		Use:     "bunn",
		Short:   "bunn - Firecracker microVM sandbox CLI",
		Version: version.String(),
		Long: `bunn is the developer-facing command-line interface for the
Bunn Burrow Firecracker microVM sandbox runtime.

The terminal run command creates, boots, attaches to, and destroys a
Firecracker microVM directly in this process. No bunn-burrowd daemon is
required.`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	rootCmd.PersistentFlags().StringVar(&format, "output", "table", "Output format: table, json, text")
	rootCmd.PersistentFlags().StringVar(&color, "color", "auto", "Color output: auto, always, never")
	rootCmd.PersistentFlags().StringVar(&logLevel, "log-level", "info", "Log level: debug, info, warn, error")
	rootCmd.PersistentFlags().StringVar(&logFormat, "log-format", "text", "Log format: text, json")
	rootCmd.PersistentFlags().BoolVar(&metricsEnabled, "metrics", false, "Enable Prometheus metrics collection")
	rootCmd.PersistentFlags().StringVar(&metricsFile, "metrics-file", "", "Write Prometheus metrics to file on exit")
	rootCmd.PersistentFlags().BoolVar(&metricsHTTP, "metrics-http", false, "Serve Prometheus metrics over HTTP during the terminal session")
	rootCmd.PersistentFlags().StringVar(&metricsHTTPAddr, "metrics-http-address", "127.0.0.1:9464", "Metrics HTTP listen address (host:port)")
	rootCmd.PersistentFlags().BoolVar(&tracingEnabled, "tracing", false, "Enable OpenTelemetry tracing")
	rootCmd.PersistentFlags().StringVar(&tracingExporter, "tracing-exporter", "none", "Trace exporter: none, file, stderr, otlp")
	rootCmd.PersistentFlags().StringVar(&tracingEndpoint, "tracing-endpoint", "", "OTLP HTTP trace endpoint (e.g. http://localhost:4318)")
	rootCmd.PersistentFlags().StringVar(&tracingFile, "tracing-file", "", "Write JSON trace spans to file")
	rootCmd.PersistentFlags().Float64Var(&tracingSampleRate, "tracing-sample-rate", 1.0, "Trace sampling rate between 0.0 and 1.0")
	rootCmd.PersistentFlags().BoolVar(&tracingInsecure, "tracing-insecure", false, "Use plain HTTP for OTLP trace exporter")

	// Bind persistent flags to Viper so CLI flags take precedence over
	// environment variables, config file values, and defaults.
	loader.BindPFlag(config.KeyOutputFormat, rootCmd.PersistentFlags().Lookup("output"))
	loader.BindPFlag(config.KeyOutputColor, rootCmd.PersistentFlags().Lookup("color"))
	loader.BindPFlag(config.KeyLoggingLevel, rootCmd.PersistentFlags().Lookup("log-level"))
	loader.BindPFlag(config.KeyLoggingFormat, rootCmd.PersistentFlags().Lookup("log-format"))
	loader.BindPFlag(config.KeyMetricsEnabled, rootCmd.PersistentFlags().Lookup("metrics"))
	loader.BindPFlag(config.KeyMetricsFile, rootCmd.PersistentFlags().Lookup("metrics-file"))
	loader.BindPFlag(config.KeyMetricsHTTPEnabled, rootCmd.PersistentFlags().Lookup("metrics-http"))
	loader.BindPFlag(config.KeyMetricsHTTPAddress, rootCmd.PersistentFlags().Lookup("metrics-http-address"))
	loader.BindPFlag(config.KeyTracingEnabled, rootCmd.PersistentFlags().Lookup("tracing"))
	loader.BindPFlag(config.KeyTracingExporter, rootCmd.PersistentFlags().Lookup("tracing-exporter"))
	loader.BindPFlag(config.KeyTracingEndpoint, rootCmd.PersistentFlags().Lookup("tracing-endpoint"))
	loader.BindPFlag(config.KeyTracingFile, rootCmd.PersistentFlags().Lookup("tracing-file"))
	loader.BindPFlag(config.KeyTracingSampleRate, rootCmd.PersistentFlags().Lookup("tracing-sample-rate"))
	loader.BindPFlag(config.KeyTracingInsecure, rootCmd.PersistentFlags().Lookup("tracing-insecure"))

	rootCmd.AddCommand(newTerminalCommand(loader))

	rootCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		// Load config (defaults + config file + env vars + bound flags).
		if _, err := loader.Load(""); err != nil {
			return err
		}

		// Read validated values from Viper (flag > env > config file > default).
		format = loader.Viper().GetString(config.KeyOutputFormat)
		color = loader.Viper().GetString(config.KeyOutputColor)

		f := output.Format(format)
		if !f.Valid() {
			return fmt.Errorf("invalid output format %q: must be table, json, or text", format)
		}
		if color != "auto" && color != "always" && color != "never" {
			return fmt.Errorf("invalid color value %q: must be auto, always, or never", color)
		}
		obsCfg := helpers.ResolveObservabilityConfig(loader)
		if err := obsCfg.Validate(); err != nil {
			return err
		}
		return nil
	}

	return rootCmd
}

// Execute runs the root command.
func Execute() int {
	cmd := NewRootCommand()
	if err := cmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
