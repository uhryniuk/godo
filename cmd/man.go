package cmd

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/uhryniuk/godo/internal/config"
)

// `godo man` — markdown docs for humans AND agents (#71 design: llms.txt /
// agents.md philosophy). The tree lives in cmd/man_docs (go:embed), prints
// to stdout by topic, and materializes to ~/.godo/docs/ on daemon boot so
// agents can read files directly without executing godo.

//go:embed man_docs
var manDocsRoot embed.FS

// manDocsFS is rooted AT man_docs so topics resolve as commands/send.md.
var manDocsFS fs.FS = func() fs.FS {
	sub, err := fs.Sub(manDocsRoot, "man_docs")
	if err != nil {
		panic(err)
	}
	return sub
}()

var (
	manList bool
	manSync bool
)

var manCmd = &cobra.Command{
	Use:   "man [topic]",
	Short: "Print markdown docs — `godo man` for the index, `godo man send` per command",
	Long: `Prints curated markdown docs. Topics are file basenames:

  godo man               the index (what godo is, doc map, quickstart)
  godo man send          the send command page
  godo man run | list | logs | attach | wait | service | daemon | ...
  godo man agent-workflow  the agent + human loop
  godo man --list        list every topic
  godo man --sync        write the whole tree to ~/.godo/docs/ (agents read
                         these files directly; the daemon re-syncs on boot)`,
	Args: cobra.MaximumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		if manSync {
			dest := config.GetDocsDir()
			if err := syncManDocs(dest); err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			}
			fmt.Printf("docs written to %s\n", dest)
			return
		}
		if manList {
			topics, err := manTopics()
			if err != nil {
				fmt.Fprintln(os.Stderr, "godo:", err)
				os.Exit(1)
			}
			for _, topic := range topics {
				fmt.Println(topic)
			}
			return
		}
		topic := "INDEX"
		if len(args) == 1 {
			topic = args[0]
		}
		body, err := readManTopic(topic)
		if err != nil {
			fmt.Fprintln(os.Stderr, "godo:", err)
			topics, terr := manTopics()
			if terr != nil {
				topics = nil
			}
			fmt.Fprintln(os.Stderr, "topics:", strings.Join(topics, ", "))
			os.Exit(1)
		}
		fmt.Print(body)
	},
}

func init() {
	manCmd.Flags().BoolVar(&manList, "list", false, "list available topics")
	manCmd.Flags().BoolVar(&manSync, "sync", false, "write the docs tree to ~/.godo/docs/")
}

// readManTopic resolves a topic name to its markdown. "index" returns the
// top-level INDEX.md.
func readManTopic(topic string) (string, error) {
	topic = strings.ToLower(strings.TrimSuffix(topic, ".md"))
	if topic == "index" || topic == "" {
		return manReadFile("INDEX.md")
	}
	var matches []string
	err := fs.WalkDir(manDocsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		base := strings.TrimSuffix(filepath.Base(p), ".md")
		if strings.EqualFold(base, topic) || strings.EqualFold(strings.TrimSuffix(p, ".md"), topic) {
			// Basename match (godo man hooks) or path match
			// (godo man config/queues) — the --list topics are paths.
			matches = append(matches, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no docs for %q — try 'godo man --list'", topic)
	case 1:
		return manReadFile(matches[0])
	default:
		return "", fmt.Errorf("ambiguous topic %q: %s", topic, strings.Join(matches, ", "))
	}
}

func manReadFile(p string) (string, error) {
	b, err := fs.ReadFile(manDocsFS, p)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// manTopics lists every doc basename (INDEX files included, suffixed with
// their directory for clarity).
func manTopics() ([]string, error) {
	var out []string
	walkErr := fs.WalkDir(manDocsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".md") {
			out = append(out, strings.TrimSuffix(p, ".md"))
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return out, nil
}

// syncManDocs materializes the embedded tree under destDir, creating any
// missing files and overwriting changed ones (idempotent, #71).
func syncManDocs(destDir string) error {
	return fs.WalkDir(manDocsFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		dest := filepath.Join(destDir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		body, err := fs.ReadFile(manDocsFS, p)
		if err != nil {
			return err
		}
		if existing, rerr := os.ReadFile(dest); rerr == nil && bytes.Equal(existing, body) {
			return nil
		}
		return os.WriteFile(dest, body, 0o644)
	})
}
