package tui

import (
	"context"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"supercli/internal/llm"
	"supercli/internal/llm/providers"
	"supercli/internal/system/config"
)

func (m Model) menuEnter() (tea.Model, tea.Cmd) {
	switch m.menu.kind {
	case menuUpdate:
		return m.selectUpdateAction()
	case menuLanguage:
		return m.selectLanguage()
	case menuActions:
		return m.selectAction()
	case menuSessions:
		return m.selectSession()
	case menuTranscript:
		return m.selectTranscriptMatch()
	case menuQueue:
		return m.runQueuedTask()
	case menuGoal:
		return m.selectGoalAction()
	case menuGoalForm:
		return m.submitGoalForm()
	case menuData:
		return m.runDataAction()
	case menuModels:
		rows := m.filteredModelRows()
		if len(rows) == 0 {
			return m, nil
		}
		selected := rows[minInt(m.menu.cursor, len(rows)-1)]
		if m.modelSwapFn == nil || m.modelSwapper == nil {
			m.appendLine(m.marker.ModelInfo(m.tr("tui.menu_actions.7384cc6f48") + selected.ID + m.tr("tui.menu_actions.48be39c342")))
			return m.closeMenu()
		}
		// Apply the swap RIGHT NOW (synchronously) on confirm:
		// rebuild the provider, persist the choice to config, and
		// kick the Codex usage refresh — all before this returns.
		// Closing the CLI immediately after picking therefore keeps
		// the model, and the HUD limit refreshes without a send.
		// (Previously this only emitted an async modelSwapRequestMsg.)
		m.applyModelSwap(selected.ID, selected.Provider)
		m.refreshTranscript()
		return m.closeMenu()
	case menuModelCatalog, menuProviderModels:
		rows := m.filteredModelRows()
		if len(rows) == 0 || m.providerMgr == nil {
			return m, nil
		}
		row := rows[minInt(m.menu.cursor, len(rows)-1)]
		if m.providerMgr.IsHiddenFor(row.Provider, row.ID) {
			m.providerMgr.ShowModelFor(row.Provider, row.ID)
		} else {
			m.providerMgr.HideModelFor(row.Provider, row.ID)
		}
		return m, nil
	case menuProviders:
		return m.openProviderModelsAtCursor()
	case menuProviderForm:
		if m.menu.formAt < len(m.menu.form)-1 {
			m.menu.formAt++
			return m, nil
		}
		if m.providerMgr != nil && m.menu.editName == "" && len(m.menu.form) >= 4 && strings.TrimSpace(m.menu.form[0]) == "" {
			m.menu.formAt = 0
			m.menu.formErr = m.tr("tui.menu_actions.202d338320")
			return m, nil
		}
		if m.providerMgr != nil && len(m.menu.form) >= 4 && strings.EqualFold(strings.TrimSpace(m.menu.form[1]), "auto") {
			return m.detectProviderProtocol()
		}
		m.menu.formErr = ""
		formSnapshot := append([]string(nil), m.menu.form...)
		editName := m.menu.editName
		wasNew := editName == ""
		savedName := ""
		if m.providerMgr != nil && len(m.menu.form) >= 4 {
			f := m.menu.form
			model := ""
			if len(f) > 4 {
				model = f[4]
			}
			var saveErr error
			if m.menu.editName != "" {
				target := m.menu.editName
				// A changed Name renames the provider (and every reference to
				// it) before the remaining fields are saved under the new name.
				if newName := strings.TrimSpace(f[0]); newName != target {
					if saveErr = m.renameProvider(target, newName); saveErr == nil {
						target = newName
						m.menu.editName = newName
						editName = newName
						f[0] = newName
					} else {
						m.menu.formAt = 0
					}
				}
				if saveErr == nil {
					typ, url, key := f[1], f[2], f[3]
					saveErr = m.providerMgr.Update(target, &typ, &url, &key, &model)
				}
				if saveErr == nil {
					savedName = target
				}
			} else if strings.TrimSpace(f[0]) != "" {
				saveErr = m.providerMgr.Add(f[0], f[1], f[2], f[3], model)
				if saveErr == nil {
					savedName = f[0]
				}
			}
			if saveErr != nil {
				m.menu.formErr = compactProviderError(saveErr)
				return m, nil
			}
			m.providerMgr.Reload()
		}
		m.returnToProvidersMenu()
		if savedName == "" || m.caps == nil {
			return m, m.probeProvidersCmd()
		}
		// Scan the provider's models and run a tiny test request
		// ("Say OK") in the background, then report the outcome.
		mgr, caps, dataDir := m.providerMgr, m.caps, m.dataDir
		verifyCmd := func() tea.Msg {
			baseMsg := providerSavedMsg{
				name:     savedName,
				form:     formSnapshot,
				editName: editName,
				wasNew:   wasNew,
			}
			failed := func(err error) providerSavedMsg {
				msg := baseMsg
				msg.err = err
				if wasNew {
					if rollbackErr := mgr.Remove(savedName); rollbackErr != nil {
						msg.rollbackErr = rollbackErr
						// Remove updates memory before persisting. Restore the
						// on-disk state if that persistence step itself failed.
						mgr.Reload()
					} else {
						msg.rolledBack = true
					}
				}
				return msg
			}

			// Probe into a temporary registry. If /models succeeds but the
			// inference request rejects the credentials, the live picker must
			// not retain ghost models from the rejected provider.
			probeCaps := llm.NewCapabilityRegistry()
			res := mgr.ScanProvider(savedName, probeCaps)
			if res.Err != nil {
				return failed(res.Err)
			}
			if len(res.Models) == 0 {
				baseMsg.body = m.tr("tui.menu_actions.d05b36cf22")
				return baseMsg
			}
			// Test request against the first model.
			var conf *config.ProviderConf
			for _, p := range mgr.Configured() {
				if p.Name == savedName {
					p := p
					conf = &p
					break
				}
			}
			if conf == nil {
				baseMsg.body = m.plural("tui.menu_actions.6a960a1a5b", len(res.Models))
				return baseMsg
			}
			model := conf.Model
			if model == "" {
				model = res.Models[0]
			}
			if err := providers.VerifyConnectionForProvider(context.Background(), conf.Type, conf.BaseURL, conf.APIKey, model, dataDir); err != nil {
				return failed(err)
			}
			caps.RegisterAll(probeCaps.All())
			baseMsg.body = m.plural("tui.menu_actions.460b558585", len(res.Models), model)
			return baseMsg
		}
		return m, tea.Batch(m.probeProvidersCmd(), verifyCmd)
	case menuProviderPredefined:
		pres := m.providerTemplateRows()
		if len(pres) == 0 {
			return m, nil
		}
		p := pres[minInt(m.menu.cursor, len(pres)-1)]
		if p.Type == config.ProviderClaude {
			next, _ := m.closeMenu()
			return next.(Model).dispatchSlashCommand(SlashCommand{Name: "login", Args: "claude"})
		}
		if p.Name == "custom" {
			m.enterMenu(interactiveMenu{kind: menuProviderForm, form: []string{"", "auto", "", "", ""}})
			return m, nil
		}
		// OpenAI is one provider with two auth methods: ChatGPT
		// account (OAuth) or API key. Ask which one to use.
		if p.Name == "openai" {
			m.enterMenu(interactiveMenu{kind: menuOpenAIAuth})
			return m, nil
		}
		m.enterMenu(interactiveMenu{
			kind:     menuProviderForm,
			form:     []string{p.Name, p.Type, p.BaseURL, "", ""},
			formAt:   0,
			editName: "",
		})
		return m, nil
	case menuOpenAIAuth:
		if m.menu.cursor == 0 {
			// Sign in with ChatGPT: open the accounts screen, which
			// lists logged-in accounts and lets the user add/remove
			// them (round-robin pool). First-time users see an empty
			// list with a single "add account" action.
			m.enterMenu(interactiveMenu{kind: menuAccounts})
			return m, nil
		}
		// API key: prefill the regular provider form.
		m.enterMenu(interactiveMenu{
			kind:   menuProviderForm,
			form:   []string{"openai", "openai", "https://api.openai.com/v1", "", ""},
			formAt: 3,
		})
		return m, nil
	case menuAccounts:
		return m.accountsMenuEnter()
	case menuProjects:
		return m.projectsMenuEnter()
	case menuReasoning:
		return m.selectReasoningEffort()
	case menuRoleEffort:
		return m.selectRoleEffort()
	case menuSettings:
		return m.settingsEnter()
	}
	return m, nil
}

func (m Model) menuSpace() (tea.Model, tea.Cmd) {
	if m.menu.kind == menuProviders && m.providerMgr != nil {
		p, ok := m.selectedConfiguredProvider()
		if !ok {
			return m, nil
		}
		if err := m.providerMgr.SetDisabled(p.Name, !p.Disabled); err != nil {
			m.setStatus(m.tr("tui.menu_actions.a3ccb1260b")+err.Error(), false)
			return m, m.statusClearCmd()
		}
		m.providerMgr.Reload()
		if p.Disabled && m.caps != nil {
			mgr, caps, name := m.providerMgr, m.caps, p.Name
			scan := func() tea.Msg {
				mgr.ScanProvider(name, caps)
				return providerScanDoneMsg{}
			}
			return m, tea.Batch(m.probeProvidersCmd(), scan)
		}
		return m, m.probeProvidersCmd()
	}
	if m.menu.kind == menuGoal {
		return m.selectGoalAction()
	}
	return m, nil
}

func (m Model) renderMenuContent() string {
	switch m.menu.kind {
	case menuInstructions:
		return m.renderInstructionsMenu()
	case menuInstructionEditor:
		return m.renderInstructionEditor()
	case menuPreview:
		return m.renderPreviewMenu()
	case menuUpdate:
		return m.renderUpdateMenu()
	case menuLanguage:
		return m.renderLanguageMenu()
	case menuUsage:
		return m.renderUsageMenu()
	case menuAttachments:
		return m.renderAttachmentsMenu()
	case menuActions:
		return m.renderActionsMenu()
	case menuSessions:
		return m.renderSessionsMenu()
	case menuTranscript:
		return m.renderTranscriptMenu()
	case menuQueue:
		return m.renderQueueMenu()
	case menuData:
		return m.renderDataMenu()
	case menuModels:
		return m.renderModelsMenu(m.tr("tui.menu_actions.f45b18a69c"), m.tr("tui.menu_actions.10c6f6b4d6"))
	case menuModelCatalog:
		return m.renderModelsMenu(m.tr("tui.menu_actions.1b43e2d030"), m.tr("tui.menu_actions.55e4764d6f"))
	case menuProviderModels:
		return m.renderModelsMenu(m.tr("tui.menu_actions.9ed5886a9a")+m.menu.provider, m.tr("tui.menu_actions.889faa3394"))
	case menuProviders:
		return m.renderProvidersMenu()
	case menuProviderForm:
		return m.renderProviderForm()
	case menuProviderPredefined:
		return m.renderPredefinedMenu()
	case menuOpenAIAuth:
		return m.renderOpenAIAuthMenu()
	case menuAccounts:
		return m.renderAccountsMenu()
	case menuProjects:
		return m.renderProjectsMenu()
	case menuGoal:
		return m.renderGoalMenu()
	case menuGoalForm:
		return m.renderGoalForm()
	case menuContextLimit:
		return m.renderContextLimitMenu()
	case menuReasoning:
		return m.renderReasoningMenu()
	case menuRoleEffort:
		return m.renderRoleEffortMenu()
	case menuSettings:
		return m.renderSettingsMenu()
	case menuCheckpoint:
		return m.renderCheckpointMenu()
	default:
		return ""
	}
}
