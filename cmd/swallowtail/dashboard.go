package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/bynine/godot-mcp-go/internal/client"
	"github.com/bynine/godot-mcp-go/internal/dashboard"
)

// runDashboard starts Swallowtail Studio (also spelled `studio`): the local web
// workspace that grew from the stats dashboard. One persistent editor
// connection, the OVERVIEW and TIMELINE stats, and the Studio panels. Long-lived.
func runDashboard(args []string) int {
	fs := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	httpPort := fs.Int("port", 8090, "Studio HTTP port (served on 127.0.0.1 only)")
	addonPort := fs.Int("addon-port", 0, "addon WebSocket port (0 = discover from --project/cwd)")
	project := fs.String("project", "", "Godot project dir for addon discovery (default: cwd)")
	fs.Usage = subHelp(fs, "Swallowtail Studio: the local web workspace (stats, scene, runtime, commands, API, playtests)",
		[]string{"swallowtail studio [--port 8090] [--project DIR] [--addon-port N]", "swallowtail dashboard ...   (the same command)"},
		`Serves http://127.0.0.1:<port>/ with one persistent connection to the editor.
Studio can change the project (inspector edits, input, the command palette), so
it answers only loopback Host and Origin headers, and every write carries a
session token minted at startup and written only into the page it serves.`)
	if rc := parseSub(fs, args); rc >= 0 {
		return rc
	}
	cwd := *project
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	// The bridge calls this on every (re)connect. A port that did not come from
	// this project's live discovery file is confirmed with project.info first,
	// as the CLI does: the default-port fallback reaches whichever editor holds
	// 9080, and Studio would otherwise edit that project. A mismatch is a
	// connection error the page shows, retried until this project's editor opens.
	resolve := func() (int, error) {
		r := client.ResolvePortSource(*addonPort, cwd)
		if r.Err != nil {
			return 0, r.Err
		}
		if m := client.CheckProject(context.Background(), r); m != nil && m.Fatal() {
			return 0, fmt.Errorf("%s. %s", m.Error(), m.Action())
		}
		return r.Port, nil
	}
	if err := client.ValidatePort(*httpPort, "--port"); err != nil {
		fmt.Fprintln(os.Stderr, "dashboard:", err)
		return 2
	}
	if r := client.ResolvePortSource(*addonPort, cwd); r.Err != nil {
		fmt.Fprintln(os.Stderr, "dashboard:", r.Err)
		return 2
	}

	root, _ := projectRootFor(*project) // optional: only the playtest panel reads files
	if err := dashboard.Run(dashboard.Options{HTTPPort: *httpPort, Resolve: resolve, ProjectDir: root}); err != nil {
		fmt.Fprintln(os.Stderr, "dashboard:", err)
		return 1
	}
	return 0
}
