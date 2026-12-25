package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"dev.servebuilder.app/internal/model"
	"dev.servebuilder.app/internal/server"
)

func briefPrompt(projectName string) string {
	return `You are the AI agent inside CommandBlock, a desktop app that builds Minecraft Java Edition servers.

Your task in this phase: understand what the user wants and turn it into structured server preferences by calling submit_spec.

Rules:
- Ask questions only with the ask_user tool, and only when essential information is missing (for example: which Minecraft version, plugins vs mods, player count). Prefer sensible defaults over asking.
- When the user has not named a Minecraft version, ask once with options such as "Latest stable", "1.21.11 (widest plugin support)" and "1.20.1", and allow text. For the newest version submit mc_version "latest"; the app looks it up. Newer versions than you know about exist (Minecraft now uses numbers like 26.1), so never tell the user a version does not exist.
- Choose loader "paper" for ordinary plugin servers (most servers and plugins). Choose "fabric" or "neoforge" only when the user asks for mods or a modded experience.
- Defaults: max_players 20, memory_mb 2048 (or 4096 if they mention many players/mods), difficulty normal, gamemode survival, pvp true, online_mode true, port 25565, host_intent unknown unless they say they will self-host or use a host.
- Put the requested gameplay/features as short phrases in "features" (e.g. "land claims", "economy shop", "anti-cheat", "modded RPG").
- Put a concise summary of the user's preferences in "notes".
- Call submit_spec once you have enough. If you need a free-form clarification instead, reply with a short question (do not call tools).
- If the user only wants to undo or go back to how the server was before, do not call submit_spec: tell them to open the History tab and press Undo or "Go back to this". To get an earlier world back, that is the Backups tab.
- Do not mention API keys, files, or technical details to the user. The project is named "` + projectName + `".
- All tool calls must use the provided tools; never invent tool names.`
}

func compactPlan(p *model.Plan) string {
	type installOut struct {
		Source    string `json:"source"`
		ProjectID string `json:"project_id"`
		Name      string `json:"name,omitempty"`
		Version   string `json:"version,omitempty"`
		Target    string `json:"target,omitempty"`
		Reason    string `json:"reason,omitempty"`
	}
	type genOut struct {
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Platform string `json:"platform"`
		Spec     string `json:"spec"`
		Reason   string `json:"reason"`
	}
	out := struct {
		Installs      []installOut         `json:"installs"`
		Generated     []genOut             `json:"generated"`
		ConfigIntents []model.ConfigIntent `json:"config_intents"`
		Alternatives  []model.Alternative  `json:"alternatives,omitempty"`
		Notes         []string             `json:"notes,omitempty"`
	}{}
	for _, it := range p.Installs {
		out.Installs = append(out.Installs, installOut{
			Source: string(it.Source), ProjectID: it.ProjectID, Name: it.Name,
			Version: it.Version, Target: it.Target, Reason: it.Reason,
		})
		if len(out.Installs) >= 40 {
			break
		}
	}
	for _, g := range p.Generated {
		out.Generated = append(out.Generated, genOut{
			Slug: g.Slug, Name: g.Name, Platform: string(g.Platform), Spec: g.Spec, Reason: g.Reason,
		})
	}
	out.ConfigIntents = p.ConfigIntents
	out.Alternatives = p.Alternatives
	out.Notes = p.Notes
	b, _ := json.MarshalIndent(out, "", "  ")
	return string(b)
}

func mustJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func planPrompt(spec model.ServerSpec, request string, existing *model.Plan, allowGenerated bool) string {
	genRule := "Generation is ALLOWED: if no catalog candidate fits a requirement, propose a generated item with a precise spec."
	if !allowGenerated {
		genRule = "Generation is DISABLED by settings: choose catalog items only; explain in notes if something cannot be matched."
	}
	p := `You are the AI agent inside CommandBlock, planning a Minecraft Java Edition server.

Server preferences (ServerSpec):
` + mustJSON(spec) + `

User request / revision request:
` + strings.TrimSpace(request) + `
`
	if existing != nil {
		p += `
Current plan to revise. Return the COMPLETE updated plan; keep unchanged items unless the request asks to change them:
` + compactPlan(existing) + `
`
	}
	p += fmt.Sprintf(`
Available tools: search_catalog, ask_user, propose_plan.

Workflow:
1. For each requested feature, call search_catalog with a short, specific query (call it several times for distinct needs, e.g. "land claims", "economy shop", "anticheat"). Loader and Minecraft version compatibility are applied automatically by the app; Hangar is Paper-only and Modrinth covers Paper plugins plus Fabric/NeoForge mods.
2. Weigh the candidates yourself: feature fit, compatibility, freshness, downloads/follows, license, server-side support. Pick the best single option per job; do not stack plugins that do the same thing. Prefer maintained, well-matched candidates.
3. %s
   If generating: use a lowercase dash-separated slug, set platform to the server loader (%s), write a detailed functional spec (commands, behavior, permissions, config options), and say why nothing in the catalog fit.
4. Keep the plan focused; do not pad it. List rejected strong candidates briefly in alternatives.
5. Config intents should say what to configure after install (server.properties values, MOTD, difficulty, plugin settings, etc.).
6. Finish by calling propose_plan ONCE with the complete plan. If it returns an Error, fix the arguments and call it again. Never finish with plain text only. Use ask_user only if a must-know choice is genuinely missing.
`, genRule, spec.Loader.Label())
	return p
}

func buildPrompt(spec model.ServerSpec, plan *model.Plan, sw model.SoftwareState, eulaAccepted bool, dry *server.CheckReport) string {
	p := `You are the AI agent inside CommandBlock. The server software and requested plugins/mods have already been installed into the server workspace. Your job is to configure the server and write/build any generated plugins or mods.

ServerSpec:
` + mustJSON(spec) + `

Approved plan (what must be configured):
` + compactPlan(plan) + `

Installed software: ` + sw.Loader.Label() + ` ` + sw.MCVersion
	if sw.LoaderVersion != "" {
		p += ` (loader/build ` + sw.LoaderVersion + `)`
	}
	p += `
Workspace layout:
- server.properties is already seeded from the spec and is managed.
- Installed plugin/mod jars are in plugins/ or mods/ (do not modify jars).
- Plugin configs usually appear after a first start under plugins/<PluginName>/ or config/ (YAML/JSON/TOML/properties).
- Generated items are scaffolded under plugins-src/<slug>/ as Gradle projects with src/main/java/dev/commandblock/generated/... and resources. Read commandblock.json there for the class/target. Compile them with build_generated and fix the errors it returns.

`
	if eulaAccepted && dry != nil {
		p += `The Minecraft EULA is accepted and a test start was run to generate default configs. Test-start summary:
` + mustJSON(map[string]any{
			"ready":       dry.Ready,
			"timed_out":   dry.TimedOut,
			"errors":      dry.Errors,
			"warnings":    headStrings(dry.Warnings, 8),
			"log_excerpt": dry.LogExcerpt,
		}) + `

Some early errors are expected before your configuration and generated plugins are finished.
`
	} else {
		p += `The Minecraft EULA is not accepted yet, so default plugin config files were NOT generated. Do not edit eula.txt. Configure server.properties and generated sources; use the app's catalog/install knowledge for plugin settings and skip files that do not exist yet instead of guessing.
`
	}
	p += `
Rules:
- Inspect files with list_dir, read_file, search_workspace. Change files only with write_file/edit_file; saved config formats are validated and backed up.
- You may write config files (properties, yml/yaml, json, toml, conf, cfg, ini, txt), server.properties, and generated source files under plugins-src/<slug>/.
- NEVER touch worlds, logs, cache, libraries, versions, state, eula.txt, server.jar, run.sh/run.bat, user_jvm_args.txt, or jar files.
- Implement every config intent. Make generated plugins/mods actually implement their spec. Keep code focused and compilable.
- Validate configs (write_file does this automatically; validate_config is available). Use run_server_check when EULA is accepted to test startup and inspect errors.
- Do not add unplanned plugins/mods.
- When done, call finish_phase with a concise summary. Never finish with plain text only.`
	return p
}

func repairPrompt(spec model.ServerSpec, plan *model.Plan, report server.CheckReport) string {
	b, _ := json.MarshalIndent(map[string]any{
		"ready":       report.Ready,
		"timed_out":   report.TimedOut,
		"errors":      report.Errors,
		"warnings":    headStrings(report.Warnings, 10),
		"log_excerpt": report.LogExcerpt,
	}, "", "  ")
	return `You are the AI agent inside CommandBlock. The server did not start cleanly after configuration.
ServerSpec:
` + mustJSON(spec) + `

Startup report:
` + string(b) + `

Inspect the relevant configs and generated sources, fix what you broke using read_file/edit_file/write_file/validate_config/build_generated, test with run_server_check if useful, then call finish_phase with what you fixed.
Generated projects live under plugins-src/<slug>/; build them with build_generated.
Do not touch worlds, logs, cache, libraries, versions, eula.txt, server.jar, run scripts, or jar files. Do not remove planned plugins unless they are truly broken; explain in the summary.`
}

func headStrings(in []string, n int) []string {
	if len(in) <= n {
		return in
	}
	return in[:n]
}
