package ui

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/download"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/localize"
)

type sendIntent func(ipc.Command)

type proxyPage struct {
	view fyne.CanvasObject

	groups          []core.GroupSnapshot
	groupOptions    map[string]string
	selectedGroupID string
	choices         []string
	snapshot        core.Snapshot
	refreshing      bool

	groupSelect *widget.Select
	automation  *widget.Check
	probe       *widget.Button
	streamProbe *widget.Button
	groupMode   *widget.Label
	// automationHelp explains a disabled toggle.
	automationHelp *widget.Label
	// focused is the last remembered group seen in a snapshot.
	focused string
	// pending counts focus commands whose echo has not arrived, by group.
	pending map[string]int
	list    *widget.List
	empty   *widget.Label
	send    sendIntent
}

type proxyItem struct {
	dot    *dot
	name   *widget.Label
	state  *widget.Label
	badge  *badge
	detail *canvas.Text
	status *fyne.Container
}

func newProxyPage(send sendIntent) *proxyPage {
	p := &proxyPage{send: send, groupOptions: make(map[string]string), pending: make(map[string]int)}
	p.groupSelect = widget.NewSelect(nil, func(label string) {
		if p.refreshing {
			return
		}
		if groupID, ok := p.groupOptions[label]; ok {
			p.selectedGroupID = groupID
			p.updateSelectedGroup()
			// The service remembers select groups and applies their stored
			// automation; its echo must not undo a later pick.
			if group := p.selectedGroup(); group != nil && selectorGroup(group.Type) {
				p.pending[groupID]++
				p.send(ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: groupID})
			}
		}
	})
	p.automation = widget.NewCheck(localize.T("Enable group automation"), func(enabled bool) {
		if p.refreshing || p.selectedGroupID == "" || !p.managedSelector() {
			return
		}
		p.send(ipc.Command{Kind: ipc.CommandSetAutomation, GroupID: p.selectedGroupID, Automation: &ipc.AutomationSetting{Enabled: enabled}})
	})
	p.probe = widget.NewButton(localize.T("Probe group"), func() {
		if p.selectedGroupID != "" && p.managedSelector() {
			p.send(ipc.Command{Kind: ipc.CommandManualProbe, GroupID: p.selectedGroupID})
		}
	})
	p.streamProbe = widget.NewButton(localize.T("Probe downloads"), func() {
		p.send(ipc.Command{Kind: ipc.CommandStreamProbe})
	})
	p.streamProbe.Disable()
	p.groupMode = widget.NewLabel("")
	p.automationHelp = widget.NewLabel(localize.T("Mihomo chooses this group's node."))
	p.automationHelp.Importance = widget.LowImportance
	p.automationHelp.Hide()
	p.list = widget.NewList(
		func() int { return len(p.choices) },
		func() fyne.CanvasObject {
			item := &proxyItem{dot: newDot(), name: widget.NewLabel(""), state: widget.NewLabel(""), badge: newBadge()}
			item.name.Truncation = fyne.TextTruncateEllipsis
			item.state.Importance = widget.HighImportance
			detail, text := mutedLine()
			item.detail = text
			lines := container.New(layout.NewCustomPaddedVBoxLayout(0), item.name, detail)
			item.status = container.New(layout.NewCustomPaddedLayout(0, 0, 0, 2*theme.Padding()), container.NewHBox(item.state, center(item.badge.object)))
			row := container.NewBorder(nil, nil, item.dot.object, item.status, lines)
			return newListRow(row, item)
		},
		func(id widget.ListItemID, object fyne.CanvasObject) {
			item := object.(*listRow[proxyItem]).item
			if id < 0 || id >= len(p.choices) {
				setLabel(item.name, "")
				setLabel(item.state, "")
				setText(item.detail, "")
				item.badge.set("", theme.ColorNamePlaceHolder)
				item.dot.set(theme.ColorNameSeparator)
				return
			}
			choice := p.choices[id]
			selected := false
			if group := p.selectedGroup(); group != nil {
				selected = choice == group.Selected
			}
			var proxy core.ProxySnapshot
			for _, candidate := range p.snapshot.Proxies {
				if candidate.GroupID == p.selectedGroupID && candidate.ID == choice {
					proxy = candidate
					break
				}
			}
			name := choice
			if proxy.Label != "" {
				name = proxy.Label
			}
			setLabel(item.name, name)
			if selected {
				setLabel(item.state, localize.T("Active"))
				item.dot.set(theme.ColorNamePrimary)
			} else {
				setLabel(item.state, "")
				item.dot.set(theme.ColorNameSeparator)
			}
			if p.notRunning() {
				item.badge.set(localize.T("not running"), theme.ColorNamePlaceHolder)
			} else {
				item.badge.set(latencyBadge(proxy, p.snapshot.Monitor))
			}
			setText(item.detail, joinNonEmpty(proxy.StabilityLabel(), proxy.StreamLabel()))
			// Border sizes the status column once; relayout only when the
			// badge or state text changed its width.
			if item.status.MinSize().Width != item.status.Size().Width {
				object.Refresh()
			}
		},
	)
	p.list.OnSelected = func(id widget.ListItemID) {
		if id >= 0 && id < len(p.choices) && p.selectedGroupID != "" && p.managedSelector() && !p.notRunning() {
			p.send(ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: p.selectedGroupID, ChoiceID: p.choices[id]})
		}
	}
	p.empty = widget.NewLabel(localize.T("No proxy groups are available"))
	header := container.NewVBox(
		p.groupSelect,
		p.groupMode,
		container.NewHBox(p.automation, p.probe, p.streamProbe),
		p.automationHelp,
	)
	p.view = container.NewBorder(header, nil, nil, nil, container.NewStack(p.empty, p.list))
	p.list.Hide()
	return p
}

func (p *proxyPage) update(snapshot core.Snapshot) {
	p.groups = snapshot.Groups
	p.snapshot = snapshot
	p.groupOptions = make(map[string]string, len(p.groups))
	p.groupSelect.Options = make([]string, 0, len(p.groups))
	// A changed remembered group wins over the current pick; an unchanged one never does.
	if snapshot.FocusedGroup != p.focused {
		p.focused = snapshot.FocusedGroup
		switch {
		case p.pending[p.focused] > 0:
			p.pending[p.focused]-- // echo of our own pick
		case slices.ContainsFunc(p.groups, func(g core.GroupSnapshot) bool { return g.ID == p.focused }):
			p.selectedGroupID = p.focused
		}
	}
	selectedExists := false
	for _, group := range p.groups {
		label := groupLabel(group)
		p.groupOptions[label] = group.ID
		p.groupSelect.Options = append(p.groupSelect.Options, label)
		if group.ID == p.selectedGroupID {
			selectedExists = true
		}
	}
	if !selectedExists {
		p.selectedGroupID = ""
		if len(p.groups) > 0 {
			p.selectedGroupID = p.groups[0].ID
		}
	}
	p.groupSelect.Selected = ""
	for _, group := range p.groups {
		if group.ID == p.selectedGroupID {
			p.groupSelect.Selected = groupLabel(group)
			break
		}
	}
	p.groupSelect.Refresh()
	p.updateSelectedGroup()
}

func (p *proxyPage) updateSelectedGroup() {
	p.choices = nil
	p.refreshing = true
	if group := p.selectedGroup(); group != nil {
		p.choices = append(p.choices, group.Proxies...)
		p.automation.SetChecked(group.AutomationEnabled)
	} else {
		p.automation.SetChecked(false)
	}
	p.refreshing = false
	group := p.selectedGroup()
	switch {
	case p.notRunning():
		p.groupMode.SetText(localize.T("Mihomo is not running; selection is available once it starts"))
	case group != nil:
		p.groupMode.SetText(groupModeText(*group))
	default:
		p.groupMode.SetText("")
	}
	if p.managedSelector() && !p.notRunning() {
		p.automation.Enable()
		p.probe.Enable()
	} else {
		p.automation.Disable()
		p.probe.Disable()
	}
	if group != nil && !p.managedSelector() {
		p.automationHelp.Show()
	} else {
		p.automationHelp.Hide()
	}
	if len(p.groups) == 0 {
		p.empty.Show()
		p.list.Hide()
	} else {
		p.empty.Hide()
		p.list.Show()
	}
	p.list.UnselectAll()
	p.list.Refresh()
}

// setStreamProbe offers a download round only to a connected steady-stream
// service; the scheduler rejects it under any other policy.
func (p *proxyPage) setStreamProbe(available bool) {
	if available {
		p.streamProbe.Enable()
	} else {
		p.streamProbe.Disable()
	}
}

func (p *proxyPage) selectedGroup() *core.GroupSnapshot {
	for i := range p.groups {
		if p.groups[i].ID == p.selectedGroupID {
			return &p.groups[i]
		}
	}
	return nil
}

// notRunning reports a group read from the profile: Mihomo cannot switch it yet.
func (p *proxyPage) notRunning() bool {
	group := p.selectedGroup()
	return group != nil && group.NotRunning
}

func selectorGroup(kind string) bool { return kind == "Selector" || kind == "select" }

func (p *proxyPage) managedSelector() bool {
	group := p.selectedGroup()
	return group != nil && selectorGroup(group.Type)
}

type subscriptionPage struct {
	view   fyne.CanvasObject
	rows   []core.SubscriptionSnapshot
	list   *widget.List
	add    *widget.Button
	empty  *widget.Label
	window fyne.Window
	send   sendIntent
	editor *subscriptionEditor
}

func newSubscriptionPage(send sendIntent, window fyne.Window) *subscriptionPage {
	p := &subscriptionPage{send: send, window: window}
	p.add = widget.NewButton(localize.T("Add subscription"), func() { p.openSubscriptionEditor(nil) })
	p.add.Importance = widget.HighImportance
	p.list = widget.NewList(
		func() int { return len(p.rows) },
		func() fyne.CanvasObject {
			item := &subscriptionItem{name: widget.NewLabel(""), source: widget.NewLabel(""), status: widget.NewLabel(""), dot: newDot(), usage: newMeter(), detail: newDetailText()}
			item.refresh = widget.NewButton(localize.T("Refresh"), func() {
				if item.id != "" {
					p.send(ipc.Command{Kind: ipc.CommandRefreshSubscription, SubscriptionID: item.id})
				}
			})
			item.activate = widget.NewButton(localize.T("Activate"), func() {
				if item.id != "" {
					p.send(ipc.Command{Kind: ipc.CommandActivateSubscription, SubscriptionID: item.id})
				}
			})
			item.delete = widget.NewButton(localize.T("Delete"), func() {
				if item.id == "" {
					return
				}
				id := item.id
				showSized(dialog.NewConfirm(localize.T("Delete subscription"), fmt.Sprintf(localize.T("Delete subscription %s and its private snapshot?"), id), func(confirmed bool) {
					if confirmed {
						p.send(ipc.Command{Kind: ipc.CommandDeleteSubscription, SubscriptionID: id})
					}
				}, p.window), p.window, messageDialogWidth, false)
			})
			item.edit = widget.NewButton(localize.T("Edit"), func() { p.editSubscription(item.id) })
			item.details = widget.NewButton(localize.T("Details"), func() {
				for _, sub := range p.rows {
					if sub.ID == item.id {
						showInformation(fmt.Sprintf(localize.T("Subscription %s"), sub.ID), subscriptionDetails(sub), p.window)
						return
					}
				}
			})
			row := sourceRow(item.dot, []*widget.Label{item.name, item.source, item.status}, item.detail, []fyne.CanvasObject{item.refresh, item.activate, item.edit, item.delete, item.details}, item.usage.object)
			return newListRow(row, item)
		},
		func(id widget.ListItemID, object fyne.CanvasObject) {
			item := object.(*listRow[subscriptionItem]).item
			if id < 0 || id >= len(p.rows) {
				item.id = ""
				setLabel(item.name, "")
				setLabel(item.source, "")
				setLabel(item.status, "")
				setDetailText(item.detail, "")
				item.dot.set(pillOff.color())
				setVisible(item.usage.object, false)
				return
			}
			subscription := p.rows[id]
			item.id = subscription.ID
			setLabel(item.name, subscription.Name)
			setLabel(item.source, sourceHostLabel(subscription.SourceHost))
			setLabel(item.status, subscriptionStatus(subscription))
			item.dot.set(rowState(subscription.Enabled, subscription.LastSuccess > 0, subscription.LastFailure).color())
			setDetailText(item.detail, joinNonEmpty(fmt.Sprintf(localize.T("Last check: %s"), detailTime(subscription.LastCheck)), fmt.Sprintf(localize.T("Next refresh: %s"), detailTime(subscription.NextDue))))
			if usage := subscription.Usage; usage != nil && usage.TotalBytes > 0 {
				item.usage.set(float64(usage.UploadedBytes+usage.DownloadedBytes)/float64(usage.TotalBytes), theme.ColorNamePrimary)
				setVisible(item.usage.object, true)
			} else {
				setVisible(item.usage.object, false)
			}
			if subscription.Active {
				item.delete.Disable()
			} else {
				item.delete.Enable()
			}
		},
	)
	p.empty = widget.NewLabel(localize.T("No subscriptions are available"))
	p.list.Hide()
	p.view = container.NewBorder(toolbar(p.add), nil, nil, nil, container.NewStack(p.empty, p.list))
	return p
}

func (p *subscriptionPage) update(rows []core.SubscriptionSnapshot) {
	p.rows = rows
	if len(rows) == 0 {
		p.empty.Show()
		p.list.Hide()
	} else {
		p.empty.Hide()
		p.list.Show()
	}
	p.list.Refresh()
}

func (p *subscriptionPage) editSubscription(id string) {
	for i := range p.rows {
		if p.rows[i].ID == id {
			subscription := p.rows[i]
			p.openSubscriptionEditor(&subscription)
			return
		}
	}
}

// openDialog reports the editor on screen so Escape can dismiss it through its
// cancel path, which releases this page's editor slot.
func (p *subscriptionPage) openDialog() dialog.Dialog {
	if p.editor == nil {
		return nil
	}
	return p.editor.dialog
}

func (p *subscriptionPage) openSubscriptionEditor(existing *core.SubscriptionSnapshot) {
	if p.editor != nil {
		return
	}
	e := &subscriptionEditor{existing: existing}
	e.name = widget.NewEntry()
	e.name.SetPlaceHolder(localize.T("Display name"))
	// The URL is typed here and never loaded from the stored profile, so showing it
	// reveals nothing the user did not enter; a masked field is uneditable in practice.
	e.source = widget.NewEntry()
	e.agent = widget.NewPasswordEntry()
	e.refresh = widget.NewEntry()
	e.timeout = widget.NewEntry()
	e.enabled = widget.NewCheck(localize.T("control.enable"), nil)
	var routes []string
	for _, route := range download.Routes {
		routes = append(routes, routeLabel(route))
	}
	policies := []string{localize.T("HTTPS only"), localize.T("Allow HTTP (insecure)")}
	tlsPolicies := []string{localize.T("Verify certificates"), localize.T("Allow invalid TLS certificates (insecure)")}
	if existing != nil {
		routes = append([]string{localize.T("Keep current")}, routes...)
		policies = append([]string{localize.T("Keep current")}, policies...)
		tlsPolicies = append([]string{localize.T("Keep current")}, tlsPolicies...)
	}
	e.route = widget.NewSelect(routes, nil)
	e.http = widget.NewSelect(policies, nil)
	e.tls = widget.NewSelect(tlsPolicies, nil)
	items := make([]*widget.FormItem, 0, 10)
	if existing == nil {
		e.id = widget.NewEntry()
		e.id.SetPlaceHolder(localize.T("Stable subscription ID"))
		e.source.SetPlaceHolder(localize.T("HTTPS URL; insecure HTTP requires explicit opt-in"))
		e.agent.SetPlaceHolder(localize.T("Optional User-Agent; default clash-pulse"))
		e.refresh.SetText("43200")
		e.timeout.SetText("30")
		e.enabled.SetChecked(true)
		e.route.SetSelected(routeLabel(download.Auto))
		e.http.SetSelected(localize.T("HTTPS only"))
		e.tls.SetSelected(localize.T("Verify certificates"))
		items = append(items, widget.NewFormItem(localize.T("Stable ID"), e.id))
	} else {
		e.name.SetText(existing.Name)
		e.source.SetPlaceHolder(localize.T("Leave blank to keep the current private URL"))
		if existing.RefreshIntervalSeconds > 0 {
			e.refresh.SetText(strconv.FormatUint(uint64(existing.RefreshIntervalSeconds), 10))
		}
		e.agent.SetPlaceHolder(localize.T("Blank keeps current; '-' resets to clash-pulse"))
		if existing.TimeoutSeconds > 0 {
			e.timeout.SetText(strconv.FormatUint(uint64(existing.TimeoutSeconds), 10))
		}
		e.enabled.SetChecked(existing.Enabled)
		e.route.SetSelected(routeLabel(download.Route(existing.Route)))
		if existing.AllowHTTP {
			e.http.SetSelected(localize.T("Allow HTTP (insecure)"))
		} else {
			e.http.SetSelected(localize.T("HTTPS only"))
		}
		if existing.AllowInvalidTLS {
			e.tls.SetSelected(localize.T("Allow invalid TLS certificates (insecure)"))
		} else {
			e.tls.SetSelected(localize.T("Verify certificates"))
		}
		items = append(items, widget.NewFormItem(localize.T("Stable ID"), widget.NewLabel(existing.ID)))
	}
	items = append(items,
		widget.NewFormItem(localize.T("Display name"), e.name),
		widget.NewFormItem(localize.T("Source URL"), e.source),
		widget.NewFormItem(localize.T("User-Agent"), e.agent),
		widget.NewFormItem("", e.enabled),
		widget.NewFormItem(localize.T("Refresh interval (seconds)"), e.refresh),
		widget.NewFormItem(localize.T("Timeout (seconds)"), e.timeout),
		widget.NewFormItem(localize.T("Connection route"), e.route),
		widget.NewFormItem(localize.T("HTTP policy"), e.http),
		widget.NewFormItem(localize.T("TLS policy"), e.tls),
	)
	p.editor = e
	title, confirm := localize.T("Add Subscription"), localize.T("Add")
	if existing != nil {
		title, confirm = localize.T("Edit Subscription"), localize.T("Save")
	}
	e.dialog = dialog.NewForm(title, confirm, localize.T("Cancel"), items, func(confirmed bool) {
		if !confirmed {
			e.source.SetText("")
			e.agent.SetText("")
			p.editor = nil
			return
		}
		command, changed, err := e.command()
		e.source.SetText("")
		e.agent.SetText("")
		p.editor = nil
		if err != nil {
			showError(err, p.window)
			return
		}
		if changed {
			p.send(command)
		}
	}, p.window)
	showSized(e.dialog, p.window, formDialogWidth, false)
}

type subscriptionEditor struct {
	existing *core.SubscriptionSnapshot
	id       *widget.Entry
	name     *widget.Entry
	source   *widget.Entry
	agent    *widget.Entry
	enabled  *widget.Check
	refresh  *widget.Entry
	timeout  *widget.Entry
	route    *widget.Select
	http     *widget.Select
	tls      *widget.Select
	dialog   *dialog.FormDialog
}

func (e *subscriptionEditor) command() (ipc.Command, bool, error) {
	creating := e.existing == nil
	id := strings.TrimSpace(e.existingID())
	if creating {
		id = strings.TrimSpace(e.id.Text)
		if !validSubscriptionID(id) {
			return ipc.Command{}, false, errors.New(localize.T("stable ID must start with a letter or number and contain only letters, numbers, '.', '_' or '-' (1-64 characters)"))
		}
	}
	name := strings.TrimSpace(e.name.Text)
	if name == "" || len(name) > 128 {
		return ipc.Command{}, false, errors.New(localize.T("display name must contain 1-128 characters"))

	}
	patch := &ipc.SubscriptionEdit{}
	if creating || name != e.existing.Name {
		patch.Name = &name
	}
	urlValue := strings.TrimSpace(e.source.Text)
	allowHTTP, httpChanged, err := policyValue(e.http.Selected, creating, localize.T("HTTPS only"), localize.T("Allow HTTP (insecure)"))
	if err != nil {
		return ipc.Command{}, false, err
	}
	if creating || urlValue != "" {
		permittedHTTP := allowHTTP != nil && *allowHTTP || !httpChanged && !creating && e.existing.AllowHTTP
		if !validSubscriptionURL(urlValue, permittedHTTP) {
			return ipc.Command{}, false, errors.New(localize.T("source URL must be HTTPS; HTTP requires explicit opt-in"))
		}
		patch.URL = &urlValue
	}
	if value := strings.TrimSpace(e.agent.Text); value != "" {
		if value == "-" {
			value = ""
		}
		if len(value) > 256 {
			return ipc.Command{}, false, errors.New(localize.T("User-Agent must be printable ASCII at most 256 bytes"))
		}
		for _, r := range value {
			if r < 0x20 || r > 0x7e {
				return ipc.Command{}, false, errors.New(localize.T("User-Agent must be printable ASCII at most 256 bytes"))
			}
		}
		patch.UserAgent = &value
	}
	if creating || e.enabled.Checked != e.existing.Enabled {
		enabled := e.enabled.Checked
		patch.Enabled = &enabled
	}
	if patch.RefreshIntervalSeconds, err = subscriptionSeconds(e.refresh, creating, "refresh interval"); err != nil {
		return ipc.Command{}, false, err
	}
	if !creating && patch.RefreshIntervalSeconds != nil && *patch.RefreshIntervalSeconds == e.existing.RefreshIntervalSeconds {
		patch.RefreshIntervalSeconds = nil
	}
	if patch.TimeoutSeconds, err = subscriptionSeconds(e.timeout, creating, "timeout"); err != nil {
		return ipc.Command{}, false, err
	}
	if !creating && patch.TimeoutSeconds != nil && *patch.TimeoutSeconds == e.existing.TimeoutSeconds {
		patch.TimeoutSeconds = nil
	}
	if e.route.Selected != localize.T("Keep current") {
		route := ""
		for _, candidate := range download.Routes {
			if routeLabel(candidate) == e.route.Selected {
				route = string(candidate)
			}
		}
		if route == "" {
			return ipc.Command{}, false, errors.New(localize.T("select a connection route"))
		}
		if creating || route != e.existing.Route && !(route == string(download.Auto) && e.existing.Route == "") {
			patch.Route = &route
		}
	}
	if creating || httpChanged && *allowHTTP != e.existing.AllowHTTP {
		patch.AllowHTTP = allowHTTP
	}
	allowTLS, tlsChanged, err := policyValue(e.tls.Selected, creating, localize.T("Verify certificates"), localize.T("Allow invalid TLS certificates (insecure)"))
	if err != nil {
		return ipc.Command{}, false, err
	}
	if creating || tlsChanged && *allowTLS != e.existing.AllowInvalidTLS {
		patch.AllowInvalidTLS = allowTLS
	}
	changed := patch.Name != nil || patch.URL != nil || patch.UserAgent != nil || patch.Enabled != nil || patch.RefreshIntervalSeconds != nil || patch.TimeoutSeconds != nil || patch.Route != nil || patch.AllowHTTP != nil || patch.AllowInvalidTLS != nil
	if !changed {
		return ipc.Command{}, false, nil
	}
	return ipc.Command{Kind: ipc.CommandPutSubscription, SubscriptionID: id, Subscription: patch}, true, nil
}

func (e *subscriptionEditor) existingID() string {
	if e.existing == nil {
		return ""
	}
	return e.existing.ID
}

func policyValue(selected string, creating bool, deny, allow string) (*bool, bool, error) {
	if selected == localize.T("Keep current") && !creating {
		return nil, false, nil
	}
	var value bool
	switch selected {
	case deny:
		value = false
	case allow:
		value = true
	default:
		return nil, false, errors.New(localize.T("select a security policy"))
	}
	return &value, true, nil
}

func subscriptionSeconds(input *widget.Entry, required bool, label string) (*uint32, error) {
	text := strings.TrimSpace(input.Text)
	if text == "" && !required {
		return nil, nil
	}
	value, err := strconv.ParseUint(text, 10, 32)
	min, max := uint64(1), uint64(300)
	if label == "refresh interval" {
		min, max = 60, 86400*30
	}
	if err != nil || value < min || value > max {
		return nil, fmt.Errorf(localize.T("%s must be between %d and %d seconds"), localize.T(label), min, max)
	}
	seconds := uint32(value)
	return &seconds, nil
}

func validSubscriptionURL(raw string, allowHTTP bool) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return false
	}
	return parsed.Scheme == "https" || allowHTTP && parsed.Scheme == "http"
}

func validSubscriptionID(id string) bool {
	if len(id) == 0 || len(id) > 64 || !subscriptionIDChar(id[0], true) {
		return false
	}
	for i := 1; i < len(id); i++ {
		if !subscriptionIDChar(id[i], false) {
			return false
		}
	}
	return true
}

func subscriptionIDChar(char byte, first bool) bool {
	alphanumeric := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9'
	return alphanumeric || !first && (char == '.' || char == '_' || char == '-')
}

type subscriptionItem struct {
	id       string
	name     *widget.Label
	source   *widget.Label
	status   *widget.Label
	refresh  *widget.Button
	activate *widget.Button
	edit     *widget.Button
	delete   *widget.Button
	details  *widget.Button
	dot      *dot
	detail   *widget.RichText
	usage    *meter
}

type resourcePage struct {
	view   fyne.CanvasObject
	rows   []core.ResourceSnapshot
	list   *widget.List
	add    *widget.Button
	empty  *widget.Label
	window fyne.Window
	send   sendIntent
	editor *resourceEditor
}

func newResourcePage(send sendIntent, window fyne.Window) *resourcePage {
	p := &resourcePage{send: send, window: window}
	p.add = widget.NewButton(localize.T("Add resource"), func() { p.openResourceEditor(nil) })
	p.add.Importance = widget.HighImportance
	p.list = widget.NewList(
		func() int { return len(p.rows) },
		func() fyne.CanvasObject {
			item := &resourceItem{name: widget.NewLabel(""), source: widget.NewLabel(""), status: widget.NewLabel(""), dot: newDot(), detail: newDetailText()}
			item.refresh = widget.NewButton(localize.T("Refresh"), func() {
				if item.id != "" {
					p.send(ipc.Command{Kind: ipc.CommandRefreshResource, ResourceID: item.id})
				}
			})
			item.details = widget.NewButton(localize.T("Details"), func() {
				for _, resource := range p.rows {
					if resource.ID == item.id {
						showInformation(fmt.Sprintf(localize.T("Resource %s"), resource.ID), resourceDetails(resource), p.window)
						return
					}
				}
			})
			item.edit = widget.NewButton(localize.T("Edit"), func() { p.editResource(item.id) })
			row := sourceRow(item.dot, []*widget.Label{item.name, item.source, item.status}, item.detail, []fyne.CanvasObject{item.refresh, item.edit, item.details})
			return newListRow(row, item)
		},
		func(id widget.ListItemID, object fyne.CanvasObject) {
			item := object.(*listRow[resourceItem]).item
			if id < 0 || id >= len(p.rows) {
				item.id = ""
				setLabel(item.name, "")
				setLabel(item.source, "")
				setLabel(item.status, "")
				setDetailText(item.detail, "")
				item.dot.set(pillOff.color())
				item.refresh.Disable()
				item.edit.Disable()
				return
			}
			resource := p.rows[id]
			item.id = resource.ID
			setLabel(item.name, resource.ID)
			setLabel(item.source, sourceHostLabel(resource.SourceHost))
			setLabel(item.status, resourceStatus(resource))
			item.dot.set(rowState(resource.Enabled, resource.Validated, resource.LastResult).color())
			setDetailText(item.detail, joinNonEmpty(fmt.Sprintf(localize.T("Last check: %s"), detailTime(resource.LastCheck)), fmt.Sprintf(localize.T("Next update: %s"), detailTime(resource.NextDue))))
			if resource.Enabled {
				item.refresh.Enable()
			} else {
				item.refresh.Disable()
			}
			item.edit.Enable()
		},
	)
	p.empty = widget.NewLabel(localize.T("No data resources are available"))
	p.list.Hide()
	p.view = container.NewBorder(toolbar(p.add), nil, nil, nil, container.NewStack(p.empty, p.list))
	return p
}

func (p *resourcePage) update(rows []core.ResourceSnapshot) {
	p.rows = rows
	if len(rows) == 0 {
		p.empty.Show()
		p.list.Hide()
	} else {
		p.empty.Hide()
		p.list.Show()
	}
	p.list.Refresh()

}

func (p *resourcePage) editResource(id string) {
	for i := range p.rows {
		if p.rows[i].ID == id {
			resource := p.rows[i]
			p.openResourceEditor(&resource)
			return
		}
	}
}

type resourceItem struct {
	id      string
	name    *widget.Label
	source  *widget.Label
	status  *widget.Label
	refresh *widget.Button
	edit    *widget.Button
	details *widget.Button
	dot     *dot
	detail  *widget.RichText
}

type filterPage struct {
	view   fyne.CanvasObject
	rows   []core.FilterSnapshot
	list   *widget.List
	add    *widget.Button
	empty  *widget.Label
	window fyne.Window
	send   sendIntent
	editor *filterEditor
}

func newFilterPage(send sendIntent, window fyne.Window) *filterPage {
	p := &filterPage{send: send, window: window}
	p.add = widget.NewButton(localize.T("Add filter"), func() { p.openFilterEditor(nil) })
	p.add.Importance = widget.HighImportance
	p.list = widget.NewList(
		func() int { return len(p.rows) },
		func() fyne.CanvasObject {
			item := &filterItem{name: widget.NewLabel(""), format: widget.NewLabel(""), status: widget.NewLabel(""), dot: newDot(), detail: newDetailText()}
			item.refresh = widget.NewButton(localize.T("Refresh"), func() {
				if item.id != "" {
					p.send(ipc.Command{Kind: ipc.CommandRefreshFilter, FilterID: item.id})
				}
			})
			item.details = widget.NewButton(localize.T("Details"), func() {
				for _, filter := range p.rows {
					if filter.ID == item.id {
						showInformation(fmt.Sprintf(localize.T("Filter %s"), filter.ID), filterDetails(filter), p.window)
						return
					}
				}
			})
			item.edit = widget.NewButton(localize.T("Edit"), func() { p.editFilter(item.id) })
			row := sourceRow(item.dot, []*widget.Label{item.name, item.format, item.status}, item.detail, []fyne.CanvasObject{item.refresh, item.edit, item.details})
			return newListRow(row, item)
		},
		func(id widget.ListItemID, object fyne.CanvasObject) {
			item := object.(*listRow[filterItem]).item
			if id < 0 || id >= len(p.rows) {
				item.id = ""
				setLabel(item.name, "")
				setLabel(item.format, "")
				setLabel(item.status, "")
				setDetailText(item.detail, "")
				item.dot.set(pillOff.color())
				item.refresh.Disable()
				item.edit.Disable()
				return
			}
			filter := p.rows[id]
			item.id = filter.ID
			setLabel(item.name, filter.ID)
			setLabel(item.format, filter.Format)
			setLabel(item.status, filterStatus(filter))
			item.dot.set(rowState(filter.Enabled, filter.Validated, filter.LastFailure).color())
			setDetailText(item.detail, joinNonEmpty(sourceHostLabel(filter.SourceHost), fmt.Sprintf(localize.T("Last success: %s"), detailTime(filter.LastSuccess)), fmt.Sprintf(localize.T("Next update: %s"), detailTime(filter.NextDue))))
			if filter.Enabled {
				item.refresh.Enable()
			} else {
				item.refresh.Disable()
			}
			item.edit.Enable()
		},
	)
	p.empty = widget.NewLabel(localize.T("No filter lists are available"))
	p.list.Hide()
	p.view = container.NewBorder(toolbar(p.add), nil, nil, nil, container.NewStack(p.empty, p.list))
	return p
}

// toolbar right-aligns a page's primary action above its list.
func toolbar(action *widget.Button) fyne.CanvasObject {
	return container.New(layout.NewCustomPaddedLayout(0, theme.Padding(), 0, 2*theme.Padding()), container.NewHBox(layout.NewSpacer(), action))
}

// listRow is a list row that carries its item, so UpdateItem finds the
// widgets to fill without a page-level lookup table. Fyne builds a throwaway
// row to measure the list on every refresh; a table would keep each one.
type listRow[T any] struct {
	widget.BaseWidget
	content fyne.CanvasObject
	item    *T
}

func newListRow[T any](content fyne.CanvasObject, item *T) *listRow[T] {
	r := &listRow[T]{content: content, item: item}
	r.ExtendBaseWidget(r)
	return r
}

func (r *listRow[T]) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(r.content)
}

func (p *filterPage) update(rows []core.FilterSnapshot) {
	p.rows = rows
	if len(rows) == 0 {
		p.empty.Show()
		p.list.Hide()
	} else {
		p.empty.Hide()
		p.list.Show()
	}
	p.list.Refresh()
}

func (p *filterPage) editFilter(id string) {
	for i := range p.rows {
		if p.rows[i].ID == id {
			filter := p.rows[i]
			p.openFilterEditor(&filter)
			return
		}
	}
}

type filterItem struct {
	id      string
	name    *widget.Label
	format  *widget.Label
	status  *widget.Label
	refresh *widget.Button
	edit    *widget.Button
	details *widget.Button
	dot     *dot
	detail  *widget.RichText
}

// sourceRow lays out a subscription, resource, or filter row: the status dot
// on the left; the cells, a muted detail line, and any extra lines in the
// middle; the actions right-aligned and vertically centered. The list draws
// the separators. Cells and detail truncate, so a long name never pushes the
// actions off the row.
func sourceRow(status *dot, cells []*widget.Label, detail *widget.RichText, actions []fyne.CanvasObject, extra ...fyne.CanvasObject) fyne.CanvasObject {
	grid := container.NewGridWithColumns(len(cells))
	for _, cell := range cells {
		cell.Truncation = fyne.TextTruncateEllipsis
		grid.Add(cell)
	}
	text := container.New(layout.NewCustomPaddedVBoxLayout(0), append([]fyne.CanvasObject{grid, detail}, extra...)...)
	buttons := container.New(layout.NewCustomPaddedLayout(0, 0, 2*theme.Padding(), 2*theme.Padding()), center(container.NewHBox(actions...)))
	return container.NewBorder(nil, nil, status.object, buttons, text)
}

// newDetailText is the muted secondary line of a source row; unlike
// mutedLine it truncates to the width it gets.
func newDetailText() *widget.RichText {
	detail := widget.NewRichText(&widget.TextSegment{Style: widget.RichTextStyle{ColorName: theme.ColorNamePlaceHolder, SizeName: sizeNameCaption, Inline: true}})
	detail.Truncation = fyne.TextTruncateEllipsis
	return detail
}

func setDetailText(detail *widget.RichText, text string) {
	segment := detail.Segments[0].(*widget.TextSegment)
	if segment.Text != text {
		segment.Text = text
		detail.Refresh()
	}
}

func (p *resourcePage) openDialog() dialog.Dialog {
	if p.editor == nil {
		return nil
	}
	return p.editor.dialog
}

func (p *resourcePage) openResourceEditor(existing *core.ResourceSnapshot) {
	if p.editor != nil {
		return
	}
	e := &resourceEditor{existing: existing}
	e.source, e.interval, e.pin = widget.NewPasswordEntry(), widget.NewEntry(), widget.NewEntry()
	e.enabled = widget.NewCheck(localize.T("control.enable"), nil)
	e.kind = widget.NewSelect([]string{"geoip.dat", "geosite.dat", "Country.mmdb", "rule-set", "rule-provider"}, nil)
	e.format = widget.NewSelect([]string{"dat", "mmdb", "yaml", "text", "mrs"}, nil)
	e.ruleType = widget.NewSelect([]string{localize.T("None"), "domain", "ipcidr", "classical"}, nil)
	items := make([]*widget.FormItem, 0, 9)
	if existing == nil {
		e.id = widget.NewEntry()
		e.id.SetPlaceHolder(localize.T("Stable resource ID"))
		e.source.SetPlaceHolder(localize.T("HTTPS URL or local path"))
		e.interval.SetText("43200")
		e.pin.SetPlaceHolder(localize.T("Optional 64-character SHA-256"))
		e.enabled.SetChecked(true)
		e.kind.SetSelected("rule-provider")
		e.format.SetSelected("yaml")
		e.ruleType.SetSelected("domain")
		items = append(items, widget.NewFormItem(localize.T("Stable ID"), e.id))
	} else {
		e.source.SetPlaceHolder(localize.T("Leave blank to keep the current private URL"))
		e.interval.SetPlaceHolder(localize.T("Leave blank to keep current"))
		e.pin.SetPlaceHolder(localize.T("Leave blank to keep current"))
		e.clearPin = widget.NewCheck(localize.T("Clear existing pin"), nil)
		e.enabled.SetChecked(existing.Enabled)
		e.kind.SetSelected(existing.Kind)
		e.format.SetSelected(existing.Format)
		ruleType := existing.RuleType
		if ruleType == "" {
			ruleType = localize.T("None")
		}
		e.ruleType.SetSelected(ruleType)
		items = append(items, widget.NewFormItem(localize.T("Stable ID"), widget.NewLabel(existing.ID)))
	}
	items = append(items, widget.NewFormItem(localize.T("Kind"), e.kind), widget.NewFormItem(localize.T("Format"), e.format), widget.NewFormItem(localize.T("Rule type"), e.ruleType), widget.NewFormItem(localize.T("Private URL / local path"), e.source), widget.NewFormItem("", e.enabled), widget.NewFormItem(localize.T("Update interval (seconds)"), e.interval), widget.NewFormItem(localize.T("Optional SHA-256 pin"), e.pin))
	if e.clearPin != nil {
		items = append(items, widget.NewFormItem("", e.clearPin))
	}
	p.editor = e
	title, confirm := localize.T("Add Data Resource"), localize.T("Add")
	if existing != nil {
		title, confirm = localize.T("Edit Data Resource"), localize.T("Save")
	}
	e.dialog = dialog.NewForm(title, confirm, localize.T("Cancel"), items, func(confirmed bool) {
		if !confirmed {
			e.source.SetText("")
			p.editor = nil
			return
		}
		command, changed, err := e.command()
		e.source.SetText("")
		p.editor = nil
		if err != nil {
			showError(err, p.window)
			return
		}
		if changed {
			p.send(command)
		}
	}, p.window)
	showSized(e.dialog, p.window, formDialogWidth, false)
}

type resourceEditor struct {
	existing *core.ResourceSnapshot
	id       *widget.Entry
	kind     *widget.Select
	format   *widget.Select
	ruleType *widget.Select
	source   *widget.Entry
	enabled  *widget.Check
	interval *widget.Entry
	pin      *widget.Entry
	clearPin *widget.Check
	dialog   *dialog.FormDialog
}

func (e *resourceEditor) command() (ipc.Command, bool, error) {
	creating := e.existing == nil
	id := ""
	if creating {
		id = strings.TrimSpace(e.id.Text)
	} else {
		id = e.existing.ID
	}
	if !validSubscriptionID(id) {
		return ipc.Command{}, false, errors.New(localize.T("stable ID must start with a letter or number and contain only letters, numbers, '.', '_' or '-' (1-64 characters)"))
	}
	kind, format, ruleType := e.kind.Selected, e.format.Selected, e.ruleType.Selected
	if ruleType == localize.T("None") {
		ruleType = ""
	}
	if !validResourceCombination(kind, format, ruleType) {
		return ipc.Command{}, false, errors.New(localize.T("select a compatible resource kind, format, and rule type"))
	}
	patch := &ipc.ResourceEdit{}
	if creating || kind != e.existing.Kind {
		patch.Kind = &kind
	}
	if creating || format != e.existing.Format {
		patch.Format = &format
	}
	if creating || ruleType != e.existing.RuleType {
		patch.RuleType = &ruleType
	}
	source := strings.TrimSpace(e.source.Text)
	if creating || source != "" {
		if !validResourceSource(source) {
			return ipc.Command{}, false, errors.New(localize.T("source must be an HTTPS URL without user information or an absolute local path"))
		}
		patch.URL = &source
	}
	if creating || e.enabled.Checked != e.existing.Enabled {
		enabled := e.enabled.Checked
		patch.Enabled = &enabled
	}
	interval, err := subscriptionSeconds(e.interval, creating, "refresh interval")
	if err != nil {
		return ipc.Command{}, false, err
	}
	patch.IntervalSeconds = interval
	pin := strings.TrimSpace(e.pin.Text)
	if pin != "" && !validResourcePin(pin) {
		return ipc.Command{}, false, errors.New(localize.T("SHA-256 pin must contain exactly 64 hexadecimal characters"))
	}
	if e.clearPin != nil && e.clearPin.Checked && pin != "" {
		return ipc.Command{}, false, errors.New(localize.T("enter a new pin or clear the existing pin, not both"))
	}
	if pin != "" {
		patch.SHA256 = &pin
	} else if e.clearPin != nil && e.clearPin.Checked {
		cleared := ""
		patch.SHA256 = &cleared
	}
	changed := patch.Kind != nil || patch.Format != nil || patch.RuleType != nil || patch.URL != nil || patch.Enabled != nil || patch.IntervalSeconds != nil || patch.SHA256 != nil
	if !changed {
		return ipc.Command{}, false, nil
	}
	return ipc.Command{Kind: ipc.CommandPutResource, ResourceID: id, Resource: patch}, true, nil
}

func validResourceCombination(kind, format, ruleType string) bool {
	switch kind {
	case "geoip.dat", "geosite.dat":
		return format == "dat" && ruleType == ""
	case "Country.mmdb":
		return format == "mmdb" && ruleType == ""
	case "rule-set", "rule-provider":
		return (format == "yaml" || format == "text" || format == "mrs") && (ruleType == "domain" || ruleType == "ipcidr" || ruleType == "classical") && (format != "mrs" || ruleType != "classical")
	default:
		return false
	}
}

func validResourceSource(raw string) bool {
	if raw == "" || len(raw) > 4096 || strings.ContainsAny(raw, "\x00\r\n") {
		return false
	}
	if filepath.IsAbs(raw) {
		return filepath.Separator != '\\' || !strings.HasPrefix(raw, `\\`)
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Opaque == ""
}

func validResourcePin(pin string) bool {
	if len(pin) != 64 {
		return false
	}
	_, err := hex.DecodeString(pin)
	return err == nil
}

func (p *filterPage) openDialog() dialog.Dialog {
	if p.editor == nil {
		return nil
	}
	return p.editor.dialog
}

func (p *filterPage) openFilterEditor(existing *core.FilterSnapshot) {
	if p.editor != nil {
		return
	}
	e := &filterEditor{existing: existing}
	e.resource, e.target = widget.NewEntry(), widget.NewEntry()
	e.format = widget.NewSelect([]string{localize.T("Keep current"), "yaml", "text", "mrs"}, nil)
	e.enabled = widget.NewCheck(localize.T("control.enable"), nil)
	items := make([]*widget.FormItem, 0, 5)
	if existing == nil {
		e.id = widget.NewEntry()
		e.id.SetPlaceHolder(localize.T("Stable filter ID"))
		e.resource.SetPlaceHolder(localize.T("Managed rule resource ID"))
		e.format = widget.NewSelect([]string{"yaml", "text", "mrs"}, nil)
		e.format.SetSelected("yaml")
		e.enabled.SetChecked(true)
		items = append(items, widget.NewFormItem(localize.T("Stable ID"), e.id))
	} else {
		e.resource.SetText(existing.ResourceID)
		e.target.SetText(existing.Target)
		if existing.Format != "" {
			e.format.SetSelected(existing.Format)
		} else {
			e.format.SetSelected(localize.T("Keep current"))
		}
		e.enabled.SetChecked(existing.Enabled)
		items = append(items, widget.NewFormItem(localize.T("Stable ID"), widget.NewLabel(existing.ID)))
	}
	items = append(items, widget.NewFormItem(localize.T("Managed resource ID"), e.resource), widget.NewFormItem(localize.T("Format"), e.format), widget.NewFormItem(localize.T("Target"), e.target), widget.NewFormItem("", e.enabled))
	p.editor = e
	title, confirm := localize.T("Add Filter List"), localize.T("Add")
	if existing != nil {
		title, confirm = localize.T("Edit Filter List"), localize.T("Save")
	}
	e.dialog = dialog.NewForm(title, confirm, localize.T("Cancel"), items, func(confirmed bool) {
		if !confirmed {
			p.editor = nil
			return
		}
		command, changed, err := e.command()
		p.editor = nil
		if err != nil {
			showError(err, p.window)
			return
		}
		if changed {
			p.send(command)
		}
	}, p.window)
	showSized(e.dialog, p.window, formDialogWidth, false)
}

type filterEditor struct {
	existing *core.FilterSnapshot
	id       *widget.Entry
	resource *widget.Entry
	format   *widget.Select
	target   *widget.Entry
	enabled  *widget.Check
	dialog   *dialog.FormDialog
}

func (e *filterEditor) command() (ipc.Command, bool, error) {
	creating := e.existing == nil
	id := ""
	if creating {
		id = strings.TrimSpace(e.id.Text)
	} else {
		id = e.existing.ID
	}
	if !validSubscriptionID(id) {
		return ipc.Command{}, false, errors.New(localize.T("stable ID must start with a letter or number and contain only letters, numbers, '.', '_' or '-' (1-64 characters)"))
	}
	resourceID := strings.TrimSpace(e.resource.Text)
	if !validSubscriptionID(resourceID) {
		return ipc.Command{}, false, errors.New(localize.T("managed resource ID must be a stable ID"))
	}
	target := strings.TrimSpace(e.target.Text)
	if target == "" || len(target) > 128 || strings.ContainsAny(target, ",\r\n\t\x00") {
		return ipc.Command{}, false, errors.New(localize.T("target must contain 1-128 characters and no commas or control characters"))
	}
	patch := &ipc.FilterEdit{}
	if creating || resourceID != e.existing.ResourceID {
		patch.ResourceID = &resourceID
	}
	if e.format.Selected != localize.T("Keep current") && (creating || e.format.Selected != e.existing.Format) {
		format := e.format.Selected
		if format != "yaml" && format != "text" && format != "mrs" {
			return ipc.Command{}, false, errors.New(localize.T("select a filter format"))
		}
		patch.Format = &format
	} else if creating {
		return ipc.Command{}, false, errors.New(localize.T("select a filter format"))
	}
	if creating || target != e.existing.Target {
		patch.Target = &target
	}
	if creating || e.enabled.Checked != e.existing.Enabled {
		enabled := e.enabled.Checked
		patch.Enabled = &enabled
	}
	changed := patch.ResourceID != nil || patch.Format != nil || patch.Target != nil || patch.Enabled != nil
	if !changed {
		return ipc.Command{}, false, nil
	}
	return ipc.Command{Kind: ipc.CommandPutFilter, FilterID: id, Filter: patch}, true, nil
}

// settingsLayout shows the section list on a card surface beside the content
// when it fits, else a dropdown above the content. Objects: surface, list,
// dropdown, content.
type settingsLayout struct{}

// settingsListWidth keeps the section list the same width for every pane.
const settingsListWidth = 168

func (settingsLayout) MinSize(objects []fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(fyne.Max(280, objects[2].MinSize().Width), 240)
}

func (settingsLayout) Layout(objects []fyne.CanvasObject, size fyne.Size) {
	surface, sidebar, dropdown, content := objects[0], objects[1], objects[2], objects[3]
	gap := theme.Padding()
	sideWidth := fyne.Max(settingsListWidth, sidebar.MinSize().Width) + 2*gap
	if size.Width >= sideWidth+gap+content.MinSize().Width {
		dropdown.Hide()
		sidebar.Show()
		surface.Show()
		surface.Move(fyne.NewPos(0, 0))
		surface.Resize(fyne.NewSize(sideWidth, size.Height))
		sidebar.Move(fyne.NewPos(gap, gap))
		sidebar.Resize(fyne.NewSize(sideWidth-2*gap, size.Height-2*gap))
		content.Move(fyne.NewPos(sideWidth+gap, 0))
		content.Resize(fyne.NewSize(size.Width-sideWidth-gap, size.Height))
		return
	}
	sidebar.Hide()
	surface.Hide()
	dropdown.Show()
	dropdown.Move(fyne.NewPos(0, 0))
	dropdown.Resize(fyne.NewSize(size.Width, dropdown.MinSize().Height))
	content.Move(fyne.NewPos(0, dropdown.Size().Height+gap))
	content.Resize(fyne.NewSize(size.Width, size.Height-dropdown.Size().Height-gap))
}

type settingsPage struct {
	view                fyne.CanvasObject
	sectionList         fyne.CanvasObject
	sectionEntries      []*sidebarEntry
	sectionSelect       *widget.Select
	sectionContent      *fyne.Container
	section             string
	sectionViews        map[string]fyne.CanvasObject
	binaryValues        [4]*widget.Label
	binarySource        *widget.Select
	showBinary          func(string)
	binaryPath          string
	threshold           *widget.Label
	urlTestDelay        *widget.Label
	stability           *widget.Label
	switchPolicy        *widget.Label
	switchPolicyHelp    *widget.RichText
	monitor             *widget.Check
	monitorState        core.MonitorSnapshot
	systemProxy         *widget.Check
	systemProxyState    core.SystemProxySnapshot
	proxyStatus         *widget.RichText
	mixedPort           *widget.Label
	mixedPortEditor     *widget.Entry
	mixedPortDialog     *dialog.FormDialog
	proxyMode           *widget.Select
	showProxyMode       func(string)
	tunEnabled          *widget.Check
	tunStack            *widget.Select
	showTunStack        func(string)
	tunDNSMode          *widget.Select
	showTunDNSMode      func(string)
	tunStatus           *widget.RichText
	tunAuthorize        *widget.Button
	tunManual           *widget.Label
	tunLeftover         *widget.RichText
	tunState            core.TunSnapshot
	tunInitialized      bool
	tunView             *fyne.Container
	interval            *widget.Select
	intervals           map[string]uint32
	refreshing          bool
	settingsInitialized bool
	send                sendIntent
	window              fyne.Window
	dns                 *dnsSettings
	services            *servicesSection
}

func newSettingsPage(send sendIntent, window fyne.Window) *settingsPage {
	p := &settingsPage{send: send, window: window, intervals: make(map[string]uint32)}
	p.dns = newDNSSettings(send, window)
	p.services = newServicesSection(send, window)
	for i, value := range binaryFieldValues(core.BinarySnapshot{}) {
		p.binaryValues[i] = widget.NewLabel(value)
	}
	configure := func(patch *ipc.ConfigPatch) {
		p.send(ipc.Command{Kind: ipc.CommandUpdateConfiguration, Config: patch})
	}
	binaryLabels := map[string]string{"system": localize.T("System"), "bundled": localize.T("Bundled")}
	p.binarySource, p.showBinary = newChoiceSelect([]string{"system", "bundled"}, func(source string) string { return binaryLabels[source] }, func(source string) {
		configure(&ipc.ConfigPatch{Binary: &source})
	})
	p.binarySource.PlaceHolder = localize.T("Not set")
	p.threshold = widget.NewLabel(localize.T("Not configured"))
	p.urlTestDelay = widget.NewLabel(localize.T("Profile default"))
	p.stability = widget.NewLabel("")
	p.switchPolicy = widget.NewLabel("")
	p.switchPolicyHelp = newHelpText("")
	p.systemProxy = widget.NewCheck("", func(enabled bool) {
		if p.refreshing {
			return
		}
		value := enabled
		configure(&ipc.ConfigPatch{SystemProxyEnabled: &value})
	})
	p.proxyStatus = newHelpText(localize.T("System proxy inactive"))
	p.mixedPort = widget.NewLabel("")
	p.proxyMode, p.showProxyMode = newChoiceSelect(core.ProxyModes, proxyModeLabel, func(mode string) {
		configure(&ipc.ConfigPatch{ProxyMode: &mode})
	})
	p.tunEnabled = widget.NewCheck("", func(enabled bool) {
		if p.refreshing {
			return
		}
		value := enabled
		configure(&ipc.ConfigPatch{TunEnabled: &value})
	})
	identity := func(value string) string { return value }
	p.tunStack, p.showTunStack = newChoiceSelect(core.TunStacks, identity, func(stack string) {
		configure(&ipc.ConfigPatch{TunStack: &stack})
	})
	p.tunDNSMode, p.showTunDNSMode = newChoiceSelect(core.TunDNSModes, identity, func(mode string) {
		configure(&ipc.ConfigPatch{TunDNSMode: &mode})
	})
	p.tunStatus = newHelpText("")
	p.tunAuthorize = widget.NewButton(localize.T("Authorize"), func() { p.send(ipc.Command{Kind: ipc.CommandAuthorizeTun}) })
	p.tunManual = widget.NewLabel("")
	p.tunManual.Selectable = true
	p.tunManual.Wrapping = fyne.TextWrapBreak
	p.tunLeftover = newHelpText(localize.T("A leftover TUN device exists while no ClashPulse Mihomo runs. ClashPulse does not remove network state it did not create."))
	tunAuthorizeRow := container.NewHBox(layout.NewSpacer(), p.tunAuthorize)
	p.tunAuthorize.Hide()
	p.tunManual.Hide()
	p.tunLeftover.Hide()
	p.monitor = widget.NewCheck("", func(enabled bool) {
		if p.refreshing {
			return
		}
		value := enabled
		p.send(ipc.Command{Kind: ipc.CommandUpdateConfiguration, Config: &ipc.ConfigPatch{MonitorEnabled: &value}})
	})
	p.interval = widget.NewSelect(nil, func(label string) {
		if p.refreshing {
			return
		}
		if seconds, ok := p.intervals[label]; ok {
			value := seconds
			p.send(ipc.Command{Kind: ipc.CommandUpdateConfiguration, Config: &ipc.ConfigPatch{MonitorIntervalSeconds: &value}})
		}
	})
	sections := []string{"Mihomo binary", "System Proxy", "TUN", "Monitor", "Services", "DNS"}
	sectionNames := make([]string, len(sections))
	for i, section := range sections {
		sectionNames[i] = localize.T("gui.settings.section." + section)
	}
	none := []fyne.CanvasObject(nil)
	button := func(text string, tapped func()) []fyne.CanvasObject {
		return []fyne.CanvasObject{widget.NewButton(text, tapped)}
	}
	p.tunView = cardBody(
		settingRow(localize.T("Enable TUN"), nil, []fyne.CanvasObject{p.tunEnabled}, p.tunStatus, tunAuthorizeRow, p.tunManual, p.tunLeftover),
		settingRow(localize.T("Stack"), nil, []fyne.CanvasObject{p.tunStack}),
		settingRow(localize.T("DNS mode"), nil, []fyne.CanvasObject{p.tunDNSMode}),
	)
	p.sectionViews = map[string]fyne.CanvasObject{
		sections[0]: settingsPane(
			settingsCard(localize.T("Version"), nil, cardBody(
				settingRow(localize.T("Desired"), p.binaryValues[0], none),
				settingRow(localize.T("Observed"), p.binaryValues[1], none),
				settingRow(localize.T("Capabilities"), p.binaryValues[2], none),
				settingRow(localize.T("Compatibility"), p.binaryValues[3], none),
			)),
			settingsCard(localize.T("Binary"), nil, cardBody(
				settingRow(localize.T("Use"), nil, []fyne.CanvasObject{p.binarySource}),
				settingRow(localize.T("Executable path"), nil, button(localize.T("Choose path..."), p.editBinaryPath)),
			)),
		),
		sections[1]: settingsPane(settingsCard(localize.T("System proxy"), nil, cardBody(
			settingRow(localize.T("Enable system proxy"), nil, []fyne.CanvasObject{p.systemProxy}, p.proxyStatus),
			settingRow(localize.T("Mixed port"), p.mixedPort, button(localize.T("Change"), p.editMixedPort), newHelpText(localize.T("HTTP, HTTPS, and SOCKS proxy port on 127.0.0.1"))),
			settingRow(localize.T("Proxy mode"), nil, []fyne.CanvasObject{p.proxyMode}),
		))),
		sections[2]: settingsPane(settingsCard(localize.T("TUN"), nil, p.tunView)),
		sections[3]: settingsPane(
			settingsCard(localize.T("Latency monitor"), nil, cardBody(
				settingRow(localize.T("Enable latency monitor"), nil, []fyne.CanvasObject{p.monitor}),
				settingRow(localize.T("Monitor interval"), nil, []fyne.CanvasObject{p.interval}),
				settingRow(localize.T("Alert threshold"), p.threshold, button(localize.T("Change"), p.editThreshold)),
				settingRow(localize.T("Probe policy"), nil, button(localize.T("Edit..."), p.editMonitorPolicy)),
			)),
			settingsCard(localize.T("Switching"), nil, cardBody(
				settingRow(localize.T("Switch policy"), p.switchPolicy, none, p.switchPolicyHelp),
				settingRow(localize.T("Switch stability"), p.stability, none),
				settingRow(localize.T("Mihomo url-test delay"), p.urlTestDelay, button(localize.T("Change"), p.editURLTestDelay)),
			)),
			settingsCard(localize.T("Notifications"), nil, cardBody(
				settingRow(localize.T("Test notification"), nil, button(localize.T("Send test"), func() {
					p.send(ipc.Command{Kind: ipc.CommandTestNotification})
				})),
			)),
		),
		sections[4]: p.services.content,
		sections[5]: p.dns.view,
	}
	selectSection := func(label string) {
		for i, name := range sectionNames {
			if label == name {
				p.selectSection(sections[i])
				return
			}
		}
	}
	// Every section stays in the tree so a theme change reaches the hidden
	// ones too; selectSection only toggles visibility.
	p.sectionContent = container.NewStack()
	for _, section := range sections {
		p.sectionViews[section].Hide()
		p.sectionContent.Add(p.sectionViews[section])
	}
	list := container.NewVBox()
	for i, section := range sections {
		entry := newSidebarEntry(section, sectionNames[i], nil, p.selectSection)
		p.sectionEntries = append(p.sectionEntries, entry)
		list.Add(entry)
	}
	p.sectionList = list
	p.sectionSelect = widget.NewSelect(sectionNames, selectSection)
	surface := newSurface(colorNameCard)
	p.view = container.New(paintLayout{settingsLayout{}, func() {
		surface.FillColor = theme.Color(colorNameCard)
		surface.StrokeColor = theme.Color(theme.ColorNameSeparator)
	}}, surface, p.sectionList, p.sectionSelect, container.NewVScroll(p.sectionContent))
	p.selectSection(sections[0])
	return p
}

func (p *settingsPage) selectSection(name string) {
	view, ok := p.sectionViews[name]
	if !ok || name == p.section {
		return
	}
	if current, ok := p.sectionViews[p.section]; ok {
		current.Hide()
	}
	p.section = name
	view.Show()
	p.view.Refresh()
	for _, e := range p.sectionEntries {
		e.setSelected(e.id == name)
	}
	if label := localize.T("gui.settings.section." + name); p.sectionSelect.Selected != label {
		p.sectionSelect.SetSelected(label)
	}
}

func (p *settingsPage) editBinaryPath() {
	input := widget.NewEntry()
	input.SetPlaceHolder(localize.T("Absolute path to Mihomo"))
	if filepath.IsAbs(p.binaryPath) {
		input.SetText(p.binaryPath)
	}
	showSized(dialog.NewForm(localize.T("Mihomo binary"), localize.T("Select"), localize.T("Cancel"), []*widget.FormItem{widget.NewFormItem(localize.T("Executable path"), input)}, func(confirmed bool) {
		if !confirmed {
			return
		}
		path := strings.TrimSpace(input.Text)
		if !filepath.IsAbs(path) || len(path) > 4096 || strings.ContainsAny(path, "\x00\r\n") {
			showError(errors.New(localize.T("select an absolute executable path")), p.window)
			return
		}
		p.send(ipc.Command{Kind: ipc.CommandUpdateConfiguration, Config: &ipc.ConfigPatch{Binary: &path}})
	}, p.window), p.window, formDialogWidth, false)
}

func (p *settingsPage) editThreshold() {
	input := widget.NewEntry()
	input.SetPlaceHolder(localize.T("Milliseconds (1-60000)"))
	if p.monitorState.AlertThresholdMillis > 0 {
		input.SetText(strconv.FormatInt(p.monitorState.AlertThresholdMillis, 10))
	}
	showSized(dialog.NewForm(localize.T("Alert threshold"), localize.T("Apply"), localize.T("Cancel"), []*widget.FormItem{widget.NewFormItem(localize.T("Milliseconds"), input)}, func(confirmed bool) {
		if !confirmed {
			return
		}
		parsed, err := strconv.ParseUint(strings.TrimSpace(input.Text), 10, 32)
		if err != nil || parsed < 1 || parsed > 60000 {
			showError(errors.New(localize.T("alert threshold must be 1-60000 ms")), p.window)
			return
		}
		value := uint32(parsed)
		p.send(ipc.Command{Kind: ipc.CommandUpdateConfiguration, Config: &ipc.ConfigPatch{AlertThresholdMillis: &value}})
	}, p.window), p.window, messageDialogWidth, false)
}

func (p *settingsPage) editMixedPort() {
	input := widget.NewEntry()
	input.SetText(p.mixedPort.Text)
	input.SetPlaceHolder(fmt.Sprintf("%d-%d", core.MixedPortMin, core.MixedPortMax))
	p.mixedPortEditor = input
	p.mixedPortDialog = dialog.NewForm(localize.T("Mixed port"), localize.T("Apply"), localize.T("Cancel"), []*widget.FormItem{widget.NewFormItem(localize.T("Port"), input)}, func(confirmed bool) {
		p.mixedPortDialog = nil
		if !confirmed {
			return
		}
		parsed, err := strconv.ParseUint(strings.TrimSpace(input.Text), 10, 32)
		if err != nil || parsed < core.MixedPortMin || parsed > core.MixedPortMax {
			showError(fmt.Errorf(localize.T("mixed port must be %d-%d"), core.MixedPortMin, core.MixedPortMax), p.window)
			return
		}
		value := uint32(parsed)
		p.send(ipc.Command{Kind: ipc.CommandUpdateConfiguration, Config: &ipc.ConfigPatch{MixedPort: &value}})
	}, p.window)
	showSized(p.mixedPortDialog, p.window, messageDialogWidth, false)
}

// updateMixedPort shows the configured port; an unchanged value leaves the label untouched.
func (p *settingsPage) updateMixedPort(port int) {
	if text := strconv.Itoa(port); p.mixedPort.Text != text {
		p.mixedPort.SetText(text)
	}
}

func (p *settingsPage) update(binary core.BinarySnapshot, monitor core.MonitorSnapshot, systemProxy core.SystemProxySnapshot, dns core.DNSSnapshot) {
	p.dns.update(dns)
	monitorChanged := !p.settingsInitialized || p.monitorState != monitor
	proxyChanged := !p.settingsInitialized || p.systemProxyState != systemProxy
	p.settingsInitialized = true
	p.monitorState, p.systemProxyState = monitor, systemProxy
	p.binaryPath = binary.Desired
	for i, value := range binaryFieldValues(binary) {
		if p.binaryValues[i].Text != value {
			p.binaryValues[i].SetText(value)
		}
	}
	p.showBinary(binary.Desired)
	if monitorChanged {
		p.threshold.SetText(monitorThresholdLabel(monitor))
		p.urlTestDelay.SetText(urlTestDelayLabel(monitor))
		p.stability.SetText(monitorStabilityLabel(monitor))
		p.switchPolicy.SetText(switchPolicyName(monitor.SwitchPolicy))
		setDetailText(p.switchPolicyHelp, switchPolicyHelp(monitor.SwitchPolicy))
	}
	if monitorChanged || proxyChanged {
		p.refreshing = true
		if proxyChanged {
			p.systemProxy.SetChecked(systemProxy.Enabled)
			if systemProxy.Active {
				setDetailText(p.proxyStatus, localize.T("Active on the local Mihomo listener"))
			} else if systemProxy.Enabled {
				setDetailText(p.proxyStatus, localize.T("Requested; waiting for a ready listener"))
			} else {
				setDetailText(p.proxyStatus, localize.T("Inactive"))
			}
		}
		if monitorChanged {
			p.monitor.SetChecked(monitor.Enabled)
			p.intervals = make(map[string]uint32)
			p.interval.Options = nil
			for _, seconds := range []uint32{5, 15, 30, 60, 300, 900} {
				p.addInterval(seconds)
			}
			if monitor.IntervalSeconds > 0 && monitor.IntervalSeconds <= 86400 {
				p.addInterval(uint32(monitor.IntervalSeconds))
			}
			p.interval.Selected = ""
			if monitor.IntervalSeconds > 0 && monitor.IntervalSeconds <= 86400 {
				p.interval.Selected = fmt.Sprintf(localize.T("%d seconds"), monitor.IntervalSeconds)
			}
			p.interval.Refresh()
		}
		p.refreshing = false
	}
}

func (p *settingsPage) updateTun(tun core.TunSnapshot) {
	if p.tunInitialized && p.tunState == tun {
		return
	}
	p.tunInitialized, p.tunState = true, tun
	p.refreshing = true
	p.tunEnabled.SetChecked(tun.Enabled)
	p.showTunStack(tun.Stack)
	p.showTunDNSMode(tun.DNSMode)
	p.refreshing = false
	lines := []string{fmt.Sprintf(localize.T("Requested %s, active %s"), yesNo(tun.Enabled), yesNo(tun.Active))}
	if reason := tunPrivilegeReason(tun.Privilege); reason != "" {
		lines = append(lines, reason)
	}
	if tun.LastFailure != "" {
		lines = append(lines, fmt.Sprintf(localize.T("Last failure: %s"), localize.T(tun.LastFailure)))
	}
	setDetailText(p.tunStatus, strings.Join(lines, "\n"))
	unsupported := tun.Privilege == core.TunPrivilegeUnsupported
	for _, control := range []fyne.Disableable{p.tunEnabled, p.tunStack, p.tunDNSMode} {
		if unsupported {
			control.Disable()
		} else {
			control.Enable()
		}
	}
	showIf(p.tunAuthorize, !unsupported && tun.Privilege != core.TunPrivilegeReady)
	manual := tun.ManualGrantCommand()
	p.tunManual.SetText(manual)
	showIf(p.tunManual, manual != "")
	showIf(p.tunLeftover, tun.Leftover)
	p.tunView.Refresh()
}

func tunPrivilegeReason(privilege string) string {
	switch privilege {
	case core.TunPrivilegeMissing:
		return localize.T("TUN privilege is not authorized")
	case core.TunPrivilegeStale:
		return localize.T("Mihomo was updated, re-authorize")
	case core.TunPrivilegeNoSUID:
		return localize.T("The private TUN copy is on a nosuid mount, so its file capability is ignored")
	case core.TunPrivilegeNoAgent:
		return localize.T("No polkit authentication agent is running; run the command below in a terminal")
	case core.TunPrivilegeUnsupported:
		return localize.T("TUN is unsupported on this platform")
	}
	return ""
}

func yesNo(value bool) string {
	if value {
		return localize.T("yes")
	}
	return localize.T("no")
}

func showIf(object fyne.CanvasObject, visible bool) {
	if visible {
		object.Show()
	} else {
		object.Hide()
	}
}

func (p *settingsPage) addInterval(seconds uint32) {
	label := fmt.Sprintf(localize.T("%d seconds"), seconds)
	if _, exists := p.intervals[label]; exists {
		return
	}
	p.intervals[label] = seconds
	p.interval.Options = append(p.interval.Options, label)
}

// routeLabel names a download route in the GUI; an unset route is automatic.
func routeLabel(route download.Route) string {
	switch route {
	case download.Direct:
		return localize.T("Direct")
	case download.SystemProxy:
		return localize.T("System proxy")
	case download.MihomoProxy:
		return localize.T("Mihomo proxy")
	default:
		return localize.T("Automatic")
	}
}
