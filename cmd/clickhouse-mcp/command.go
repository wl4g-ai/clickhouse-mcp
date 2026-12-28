package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/wl4g-ai/clickhouse-mcp/internal/requestlog"
	"github.com/wl4g-ai/clickhouse-mcp/internal/tools"
	"go.yaml.in/yaml/v3"
)

type commandOptions struct {
	transport   string
	port        int
	metricsPort int
	configPath  string
	envPath     string
	backend     string
	verbose     int
}

func newCommand() (*cobra.Command, error) {
	var opts commandOptions
	var printConfig bool
	cmd := &cobra.Command{
		Use:           serverName + " [OPTIONS] [TOOL_NAME]",
		Short:         "Query ClickHouse through MCP or the command line",
		Version:       version,
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		Example:       "  clickhouse-mcp -t http -p 8080\n  clickhouse-mcp -t cli list\n  clickhouse-mcp -t cli run_query --query='SELECT 1'",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if printConfig {
				data, err := yaml.Marshal(defaultProfileConfig())
				if err != nil {
					return err
				}
				_, err = cmd.OutOrStdout().Write(data)
				return err
			}
			return opts.serve(cmd)
		},
	}
	cmd.SetVersionTemplate("{{.Version}}\n")
	cmd.CompletionOptions.DisableDefaultCmd = true
	flags := cmd.PersistentFlags()
	flags.StringVarP(&opts.transport, "transport", "t", "stdio", "Transport mode (stdio, http, or cli)")
	flags.IntVarP(&opts.port, "port", "p", 8080, "HTTP server port")
	flags.IntVar(&opts.metricsPort, "metrics-port", 0, "Override mgmt.port (0 uses config)")
	flags.StringVarP(&opts.configPath, "config", "c", "", "Runtime YAML configuration file")
	flags.StringVarP(&opts.envPath, "env-file", "E", "", "KEY=VALUE environment file")
	flags.StringVar(&opts.backend, "backend", "", "Backend profile (required when backends are configured)")
	flags.IntVarP(&opts.verbose, "verbose", "v", 0, "Request and response logging verbosity (0–10)")
	cmd.Flags().BoolP("version", "V", false, "Print version and exit")
	cmd.Flags().BoolVar(&printConfig, "print-default-config", false, "Print default config.yaml and exit")
	if err := addToolCommands(cmd, opts.runTool); err != nil {
		return nil, err
	}
	return cmd, nil
}

func (opts *commandOptions) serve(cmd *cobra.Command) error {
	switch opts.transport {
	case "stdio", "http":
	case "cli":
		return errors.New("tool name is required (use -t cli list)")
	default:
		return fmt.Errorf("unknown transport %q (use stdio, http, or cli)", opts.transport)
	}
	return opts.withTools(cmd, func(cfg *config, registry *tools.Registry, logger *slog.Logger) error {
		traffic := requestlog.New(cmd.ErrOrStderr(), cfg.Verbose)
		if opts.transport == "http" {
			return serveHTTP(cmd.Context(), cfg, registry, logger, traffic, opts.port, opts.metricsPort)
		}
		return serveStdio(cmd.Context(), registry, logger, traffic, cmd.InOrStdin(), cmd.OutOrStdout())
	})
}

func (opts *commandOptions) withTools(cmd *cobra.Command, run func(*config, *tools.Registry, *slog.Logger) error) error {
	if opts.port < 0 || opts.port > 65535 || opts.metricsPort < 0 || opts.metricsPort > 65535 {
		return errors.New("ports must be between 0 and 65535")
	}
	if opts.verbose < 0 || opts.verbose > 10 {
		return errors.New("verbose must be between 0 and 10")
	}
	cfg, err := loadConfig(opts.configPath, opts.envPath, opts.backend)
	if err != nil {
		return fmt.Errorf("config error: %w", err)
	}
	if cmd.Flags().Changed("verbose") {
		cfg.Verbose = opts.verbose
	}
	logger := slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: cfg.LogLevel}))
	if cfg.Backend != "" {
		logger = logger.With("backend", cfg.Backend)
	}
	return withRegistry(cmd.Context(), cfg, logger, func(registry *tools.Registry) error {
		return run(cfg, registry, logger)
	})
}

func (opts *commandOptions) runTool(cmd *cobra.Command, name string, arguments json.RawMessage) error {
	if opts.transport != "cli" {
		return fmt.Errorf("%s requires --transport cli", name)
	}
	if name == "list" {
		defs := newRegistry(nil, true).Definitions()
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Available subcommands (%d):\n", len(defs)); err != nil {
			return err
		}
		for _, def := range defs {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  %-24s %s\n", def.Name, def.Description); err != nil {
				return err
			}
		}
		return nil
	}
	return opts.withTools(cmd, func(cfg *config, registry *tools.Registry, _ *slog.Logger) error {
		tool, _ := registry.Get(name)
		start := time.Now()
		result, err := tool.Call(cmd.Context(), arguments)
		lines := make([]string, 0, len(result.Content))
		for _, content := range result.Content {
			lines = append(lines, content.Text)
		}
		output := strings.Join(lines, "\n")
		if err == nil && result.IsError {
			err = errors.New(output)
		}
		traffic := requestlog.New(cmd.ErrOrStderr(), cfg.Verbose)
		if traffic.Enabled(1) {
			response := output
			if err != nil {
				response = err.Error()
			}
			attrs := []slog.Attr{slog.String("tool", name), slog.Duration("duration", time.Since(start)), slog.Bool("is_error", err != nil)}
			if traffic.Enabled(4) {
				var fields map[string]json.RawMessage
				if json.Unmarshal(arguments, &fields) == nil {
					attrs = append(attrs, slog.Any("argument_names", slices.Sorted(maps.Keys(fields))))
				}
			}
			traffic.Exchange(cmd.Context(), "cli", append(attrs, traffic.Bytes("request_body", arguments),
				traffic.Body("response_body", int64(len(response)), response))...)
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), strings.TrimRight(output, "\n"))
		return err
	})
}

func addToolCommands(root *cobra.Command, run func(*cobra.Command, string, json.RawMessage) error) error {
	root.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List all available tools",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return run(cmd, "list", nil) },
	})
	for _, def := range newRegistry(nil, true).Definitions() {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
			return fmt.Errorf("tool %s input schema: %w", def.Name, err)
		}
		cmd := &cobra.Command{
			Use:     def.Name,
			Short:   def.Description,
			Args:    cobra.NoArgs,
			Example: "  " + root.Name() + " -t cli " + def.Name + " --help",
			RunE: func(cmd *cobra.Command, _ []string) error {
				args := make(map[string]string, len(schema.Properties))
				cmd.Flags().Visit(func(flag *pflag.Flag) {
					if _, ok := schema.Properties[flag.Name]; ok {
						args[flag.Name] = flag.Value.String()
					}
				})
				data, err := json.Marshal(args)
				if err != nil {
					return err
				}
				return run(cmd, def.Name, data)
			},
		}
		for name := range schema.Properties {
			cmd.Flags().String(name, "", "Tool argument "+name)
		}
		for _, name := range schema.Required {
			if err := cmd.MarkFlagRequired(name); err != nil {
				return fmt.Errorf("tool %s required argument: %w", def.Name, err)
			}
		}
		root.AddCommand(cmd)
	}
	return nil
}
