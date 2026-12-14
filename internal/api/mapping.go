// SPDX-FileCopyrightText: (C) 2026 Intel Corporation
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"strings"
	"time"

	httpapi "github.com/open-edge-platform/image-composer-tool/internal/api/http"
	"github.com/open-edge-platform/image-composer-tool/internal/api/service"
)

// This file maps the service layer's plain domain types to the generated
// OpenAPI contract types (internal/api/http) and back. Keeping the conversions
// here leaves the handlers thin and the service free of HTTP/contract types.

// optStr returns nil for an empty string, else a pointer to it — for optional
// (omitempty) string fields in the generated types.
func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// optStrs returns nil for an empty slice, else a pointer to it. Omitting rather
// than emitting `[]` keeps "the server has nothing to say here" distinct from
// "the server says the list is empty" for clients that check presence.
func optBool(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}

func optStrs(v []string) *[]string {
	if len(v) == 0 {
		return nil
	}
	return &v
}

// --- inbound: generated request types -> service types ---

func toSelection(r httpapi.ComposeRequest) service.Selection {
	sel := service.Selection{
		Vertical:  r.Vertical,
		Platform:  r.Platform,
		OS:        r.Os,
		ImageType: r.ImageType,
	}
	if r.Sku != nil {
		sel.SKU = *r.Sku
	}
	if r.Kernel != nil {
		sel.Kernel = *r.Kernel
	}
	if r.ImageName != nil {
		sel.ImageName = *r.ImageName
	}
	if r.TemplateYaml != nil {
		sel.TemplateYAML = *r.TemplateYaml
	}
	if r.BaseImage != nil {
		sel.BaseImage = *r.BaseImage
	}
	if r.Packages != nil {
		sel.Packages = *r.Packages
	}
	if r.Repos != nil {
		sel.Repos = *r.Repos
	}
	sel.Disk = toDiskOverride(r.Disk)
	sel.Credentials = toCredentials(r.Credentials)
	sel.NewUsers = toNewUsers(r.Users)
	if r.Commands != nil && len(*r.Commands) > 0 {
		sel.Commands = *r.Commands
	}
	return sel
}

// toCredentials converts supplied logins to the service type. Values are
// copied as-is: validating them (and hashing the password) needs the resolved
// template, which only the service has.
func toCredentials(creds *[]httpapi.CredentialInput) []service.CredentialInput {
	if creds == nil || len(*creds) == 0 {
		return nil
	}
	out := make([]service.CredentialInput, 0, len(*creds))
	for _, c := range *creds {
		out = append(out, service.CredentialInput{
			User:             c.User,
			Password:         derefStr(c.Password),
			SSHAuthorizedKey: derefStr(c.SshAuthorizedKey),
		})
	}
	return out
}

// toNewUsers converts accounts to create to the service type. Copied as-is for
// the same reason toCredentials does: the checks that matter (name collisions
// against the template, password hashing) need the resolved template.
func toNewUsers(users *[]httpapi.NewUserInput) []service.NewUserInput {
	if users == nil || len(*users) == 0 {
		return nil
	}
	out := make([]service.NewUserInput, 0, len(*users))
	for _, u := range *users {
		n := service.NewUserInput{
			User:             u.User,
			Password:         derefStr(u.Password),
			SSHAuthorizedKey: derefStr(u.SshAuthorizedKey),
			Shell:            derefStr(u.Shell),
			Home:             derefStr(u.Home),
			StartupScript:    derefStr(u.StartupScript),
			PasswordMaxAge:   u.PasswordMaxAge,
		}
		if u.Sudo != nil {
			n.Sudo = *u.Sudo
		}
		if u.Groups != nil {
			n.Groups = *u.Groups
		}
		out = append(out, n)
	}
	return out
}

// toDiskOverride converts the generated disk override to the service type.
// oapi-codegen renders the nested arrays as anonymous structs, so the copy is
// spelled out rather than being a type conversion. Values are copied as-is —
// validation is the service's job (service.ValidateDisk), since nothing checks
// a request body against the spec at runtime.
func toDiskOverride(d *httpapi.DiskOverride) *service.DiskOverride {
	if d == nil {
		return nil
	}
	out := &service.DiskOverride{
		Name:    d.Name,
		Path:    derefStr(d.Path),
		Size:    derefStr(d.Size),
		MaxSize: derefStr(d.MaxSize),
	}
	if d.PartitionTableType != nil {
		out.PartitionTableType = string(*d.PartitionTableType)
	}
	if d.ExtendLastPartitionToFillDisk != nil {
		out.ExtendLastPartitionToFillDisk = *d.ExtendLastPartitionToFillDisk
	}
	if p := d.SelectionPolicy; p != nil {
		pol := &service.DiskPolicyOverride{
			ExcludeRemovable: p.ExcludeRemovable,
			RequireEmpty:     p.RequireEmpty,
		}
		if p.Strategy != nil {
			pol.Strategy = string(*p.Strategy)
		}
		out.SelectionPolicy = pol
	}
	if d.Artifacts != nil {
		for _, a := range *d.Artifacts {
			art := service.DiskArtifactOverride{Type: string(a.Type)}
			if a.Compression != nil {
				art.Compression = string(*a.Compression)
			}
			out.Artifacts = append(out.Artifacts, art)
		}
	}
	if d.Partitions != nil {
		for _, p := range *d.Partitions {
			part := service.DiskPartitionOverride{
				ID:           derefStr(p.Id),
				Index:        p.Index,
				Name:         derefStr(p.Name),
				Type:         derefStr(p.Type),
				TypeUUID:     derefStr(p.TypeUUID),
				FsLabel:      derefStr(p.FsLabel),
				Start:        derefStr(p.Start),
				End:          derefStr(p.End),
				MountPoint:   derefStr(p.MountPoint),
				MountOptions: derefStr(p.MountOptions),
			}
			if p.FsType != nil {
				part.FsType = string(*p.FsType)
			}
			if p.Flags != nil {
				part.Flags = *p.Flags
			}
			out.Partitions = append(out.Partitions, part)
		}
	}
	return out
}

// derefStr is optStr's inverse: nil becomes "".
func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func toBuildRequest(r httpapi.BuildRequest) service.BuildRequest {
	req := service.BuildRequest{}
	if r.Compose != nil {
		sel := toSelection(*r.Compose)
		req.Compose = &sel
	}
	if r.Yaml != nil {
		req.YAML = *r.Yaml
	}
	if r.OepInstallerToken != nil {
		req.OEPInstallerToken = strings.TrimSpace(*r.OepInstallerToken)
	}
	return req
}

// --- outbound: service types -> generated response types ---

func fromManifest(m *service.Manifest) httpapi.Manifest {
	out := httpapi.Manifest{
		Combinations: make([]httpapi.Combination, len(m.Combinations)),
		Verticals:    fromVerticals(m.Verticals),
		Skus:         fromSKUs(m.SKUs),
		Platforms:    fromOptions(m.Platforms),
		Targets:      make([]httpapi.Target, len(m.Targets)),
	}
	for i, c := range m.Combinations {
		out.Combinations[i] = httpapi.Combination{
			Vertical:  c.Vertical,
			Sku:       optStr(c.SKU),
			Platform:  c.Platform,
			Os:        c.OS,
			Kernel:    optStr(c.Kernel),
			ImageType: c.ImageType,
			Template:  c.Template,
		}
	}
	for i, t := range m.Targets {
		out.Targets[i] = httpapi.Target{
			Id:          t.ID,
			DisplayName: t.DisplayName,
			Os:          t.OS,
			Arch:        t.Arch,
		}
	}
	if len(m.Kernels) > 0 {
		kernels := fromOptions(m.Kernels)
		out.Kernels = &kernels
	}
	return out
}

// fromPackageRepoList maps the repository catalog to the wire type. Priority is
// always populated by the service (unset entries get the default), so it is
// emitted rather than omitted — the UI shows it, and a missing value would read
// as "no priority" instead of "the default".
func fromPackageRepoList(repos []service.PackageRepo) httpapi.PackageRepoList {
	out := httpapi.PackageRepoList{Repos: make([]httpapi.PackageRepo, len(repos))}
	for i, r := range repos {
		out.Repos[i] = fromPackageRepo(r)
	}
	return out
}

// fromPackageRepo maps one catalog repo to the wire type.
func fromPackageRepo(r service.PackageRepo) httpapi.PackageRepo {
	priority := r.Priority
	// Only whether the repo has curated packages is published, not which —
	// the filtering stays server-side behind `curated=true`. Without the
	// flag a client cannot tell "no curated picks defined" from "curated
	// search returned nothing", so it would have to offer a toggle that
	// yields an empty list.
	hasCurated := len(r.CuratedPackages) > 0
	// Likewise only whether a signing key is known, not the key URL. A
	// client needs the flag to say plainly that enabling this repo means
	// fetching its packages unverified; it has no use for the URL itself.
	hasKey := r.HasSigningKey()
	return httpapi.PackageRepo{
		Id:                 r.ID,
		DisplayName:        r.DisplayName,
		Url:                r.URL,
		Description:        optStr(r.Description),
		EnabledByDefault:   r.EnabledByDefault,
		Priority:           &priority,
		HasCuratedPackages: &hasCurated,
		HasSigningKey:      &hasKey,
	}
}

// fromEdgePack maps the resolved Edge Pack to the wire type.
//
// Every domain is emitted, available or not — the service already decided which
// this target supports, and a client needs the unavailable ones to show them
// locked with a reason rather than drop them silently.
func fromEdgePack(p *service.EdgePack) httpapi.EdgePack {
	out := httpapi.EdgePack{
		Id:            p.ID,
		DisplayName:   p.DisplayName,
		Description:   optStr(p.Description),
		Repo:          p.Repo,
		RepoAvailable: p.RepoAvailable,
		BaseRuntimes:  make([]httpapi.EdgePackBaseRuntime, len(p.BaseRuntimes)),
		Domains:       make([]httpapi.EdgePackDomain, len(p.Domains)),
	}
	if p.VersionsPending {
		pending := true
		out.VersionsPending = &pending
	}
	for i, r := range p.BaseRuntimes {
		out.BaseRuntimes[i] = httpapi.EdgePackBaseRuntime{
			Id:                r.ID,
			DisplayName:       r.DisplayName,
			Package:           fromEdgePackPackage(r.Package),
			Available:         r.Available,
			UnavailableReason: optStr(r.UnavailableReason),
			RequiresRepos:     optStrs(r.RequiresRepos),
			Includes:          fromEdgePackIncluded(r.Includes),
		}
	}
	for i, d := range p.Domains {
		out.Domains[i] = httpapi.EdgePackDomain{
			Id:                d.ID,
			DisplayName:       d.DisplayName,
			Description:       optStr(d.Description),
			Available:         d.Available,
			UnavailableReason: optStr(d.UnavailableReason),
			RequiresRepos:     optStrs(d.RequiresRepos),
			Packages:          fromEdgePackPackages(d.Packages),
		}
	}
	return out
}

// fromEdgePackIncluded maps a runtime's dependency tree, returning nil for an
// empty level so `includes` is omitted rather than emitted as `[]`.
func fromEdgePackIncluded(inc []service.EdgePackIncluded) *[]httpapi.EdgePackIncludedPackage {
	if len(inc) == 0 {
		return nil
	}
	out := make([]httpapi.EdgePackIncludedPackage, len(inc))
	for i, p := range inc {
		out[i] = httpapi.EdgePackIncludedPackage{
			Name:        p.Name,
			Description: optStr(p.Description),
			Version:     optStr(p.Version),
			Includes:    fromEdgePackIncluded(p.Includes),
		}
	}
	return &out
}

func fromEdgePackPackages(pkgs []service.EdgePackPackage) []httpapi.EdgePackPackage {
	out := make([]httpapi.EdgePackPackage, len(pkgs))
	for i, p := range pkgs {
		out[i] = fromEdgePackPackage(p)
	}
	return out
}

// fromEdgePackPackage maps one pack package. Version and Versions are omitted
// rather than emitted empty when the index could not be read: the client treats
// their absence as "no pinnable versions known" and offers the package at
// latest, where an empty `versions: []` would read as "this package has no
// versions at all".
func fromEdgePackPackage(p service.EdgePackPackage) httpapi.EdgePackPackage {
	out := httpapi.EdgePackPackage{
		Name:        p.Name,
		Description: optStr(p.Description),
		Version:     optStr(p.Version),
	}
	if len(p.Versions) > 0 {
		versions := make([]httpapi.PackageVersion, len(p.Versions))
		for i, v := range p.Versions {
			versions[i] = httpapi.PackageVersion{Version: v.Version, Repository: v.RepoID}
		}
		out.Versions = &versions
	}
	return out
}

// fromPackageSearchResults maps a search's hits to the wire type. Repository
// is the hit's RepoID — the same id the `repos` filter param and
// /package-repos both use, so a client can round-trip one into the other.
func fromPackageSearchResults(query string, hits []service.PackageSearchHit, total int, unavailable []string) httpapi.PackageSearchResults {
	out := httpapi.PackageSearchResults{
		Packages: fromPackageSearchHits(hits),
		Query:    query,
		Total:    total,
	}
	if len(unavailable) > 0 {
		out.UnavailableRepos = &unavailable
	}
	return out
}

// fromPackageSearchHits maps hits to the wire type. Shared with the SSE search
// stream, so a package looks identical however it reached the client.
func fromPackageSearchHits(hits []service.PackageSearchHit) []httpapi.PackageSearchResult {
	out := make([]httpapi.PackageSearchResult, len(hits))
	for i, h := range hits {
		versions := make([]httpapi.PackageVersion, len(h.Versions))
		for j, v := range h.Versions {
			versions[j] = httpapi.PackageVersion{Version: v.Version, Repository: v.RepoID}
		}
		out[i] = httpapi.PackageSearchResult{
			Name:        h.Name,
			Version:     h.Version,
			Description: optStr(h.Description),
			Repository:  h.RepoID,
			Versions:    &versions,
		}
	}
	return out
}

func fromOptions(opts []service.Option) []httpapi.Option {
	out := make([]httpapi.Option, len(opts))
	for i, o := range opts {
		out[i] = httpapi.Option{Id: o.ID, DisplayName: o.DisplayName}
	}
	return out
}

func fromSKUs(skus []service.SKU) []httpapi.Sku {
	out := make([]httpapi.Sku, len(skus))
	for i, s := range skus {
		out[i] = httpapi.Sku{Id: s.ID, DisplayName: s.DisplayName, KernelLabel: optStr(s.KernelLabel)}
	}
	return out
}

func fromVerticals(vs []service.Vertical) []httpapi.Vertical {
	out := make([]httpapi.Vertical, len(vs))
	for i, v := range vs {
		out[i] = httpapi.Vertical{Id: v.ID, DisplayName: v.DisplayName, SkuLabel: optStr(v.SKULabel)}
		if v.PlatformFirst {
			out[i].PlatformFirst = &v.PlatformFirst
		}
	}
	return out
}

func fromSummary(s *service.ComposeSummary) *httpapi.ComposeSummary {
	if s == nil {
		return nil
	}
	return &httpapi.ComposeSummary{
		Vertical:         s.Vertical,
		Sku:              s.SKU,
		Platform:         s.Platform,
		Os:               s.OS,
		Kernel:           optStr(s.Kernel),
		ImageType:        s.ImageType,
		ImageName:        s.ImageName,
		ImageVersion:     s.ImageVersion,
		Description:      s.Description,
		Architecture:     s.Architecture,
		KernelVersion:    s.KernelVersion,
		PackageCount:     s.PackageCount,
		DiskSize:         s.DiskSize,
		PartitionCount:   s.PartitionCount,
		PartitionTable:   s.PartitionTable,
		Hostname:         s.Hostname,
		BaseImage:        optStr(s.BaseImage),
		BaseImageMissing: optBool(s.BaseImageMissing),

		Advanced: fromAdvancedChanges(s.Advanced),
	}
}

func fromAdvancedChanges(a *service.AdvancedChanges) *httpapi.AdvancedChanges {
	if a == nil {
		return nil
	}
	out := &httpapi.AdvancedChanges{
		ImageName:      optStr(a.ImageName),
		BaseImage:      optStr(a.BaseImage),
		Packages:       optStrs(a.Packages),
		Repos:          optStrs(a.Repos),
		NewUsers:       optStrs(a.NewUsers),
		CredentialsFor: optStrs(a.CredentialsFor),

		CommandsReordered: optBool(a.CommandsReordered),
	}
	if d := a.Disk; d != nil {
		parts := make([]httpapi.DiskPartitionSummary, len(d.Partitions))
		for i, p := range d.Partitions {
			parts[i] = httpapi.DiskPartitionSummary{
				Id: optStr(p.ID), FsType: optStr(p.FsType), MountPoint: optStr(p.MountPoint),
				Start: optStr(p.Start), End: optStr(p.End),
			}
		}
		out.Disk = &httpapi.DiskChangeSummary{
			Size:           optStr(d.Size),
			PartitionTable: optStr(d.PartitionTable),
		}
		if len(parts) > 0 {
			out.Disk.Partitions = &parts
		}
	}
	return out
}

// fromComposeResult maps the compose outcome onto the contract type. deltaYaml
// is omitempty in the spec, so a selection with no overrides doesn't send it. basePackages and baseYaml are also omitempty, but
// basePackages is populated regardless of overrides (see ComposeResult).
func fromComposeResult(r *service.ComposeResult) httpapi.ComposeResponse {
	out := httpapi.ComposeResponse{
		Template:  r.Template,
		Yaml:      r.YAML,
		Summary:   *fromSummary(&r.Summary),
		DeltaYaml: optStr(r.DeltaYAML),
		BaseYaml:  optStr(r.BaseYAML),
	}
	out.TemplateYaml = optStr(r.TemplateYAML)
	if len(r.BasePackages) > 0 {
		basePackages := r.BasePackages
		out.BasePackages = &basePackages
	}
	out.TemplateRepos = optStrs(r.TemplateRepos)
	if len(r.TemplateOnlyRepos) > 0 {
		extra := make([]httpapi.PackageRepo, len(r.TemplateOnlyRepos))
		for i, tr := range r.TemplateOnlyRepos {
			extra[i] = fromPackageRepo(tr)
		}
		out.TemplateOnlyRepos = &extra
	}
	if len(r.Credentials) > 0 {
		creds := make([]httpapi.CredentialRequirement, 0, len(r.Credentials))
		for _, c := range r.Credentials {
			creds = append(creds, httpapi.CredentialRequirement{
				User:      c.User,
				Sudo:      c.Sudo,
				Required:  c.Required,
				Satisfied: c.Satisfied,
			})
		}
		out.Credentials = &creds
	}
	if r.OEPInstaller.Uses {
		out.OepInstaller = &httpapi.OEPInstallerInfo{Uses: true, ServerToken: r.OEPInstaller.ServerToken}
	}
	if len(r.CommandSections) > 0 {
		sections := make([]httpapi.CommandSection, len(r.CommandSections))
		for i, cs := range r.CommandSections {
			sections[i] = httpapi.CommandSection{Comment: optStr(cs.Comment), Commands: cs.Commands}
		}
		out.CommandSections = &sections
	}
	return out
}

// fromValidationResult maps the service's structured validation result onto the
// contract type. errors/warnings are omitempty in the spec, so empty slices map
// to nil rather than []; valid is required, so it is always sent.
func fromValidationResult(r *service.ValidationResult) httpapi.ValidationResponse {
	return httpapi.ValidationResponse{
		Valid:    r.Valid,
		Errors:   fromValidationIssues(r.Errors),
		Warnings: fromValidationIssues(r.Warnings),
	}
}

func fromValidationIssues(issues []service.ValidationIssue) *[]httpapi.ValidationIssue {
	if len(issues) == 0 {
		return nil
	}
	out := make([]httpapi.ValidationIssue, len(issues))
	for i, iss := range issues {
		out[i] = httpapi.ValidationIssue{
			Path:     iss.Path,
			Message:  iss.Message,
			Severity: httpapi.ValidationIssueSeverity(iss.Severity),
		}
	}
	return &out
}

func fromBuildAccepted(a *service.BuildAccepted) httpapi.BuildAccepted {
	return httpapi.BuildAccepted{
		BuildId: a.BuildID,
		Status:  httpapi.BuildStatus(a.Status),
		LogsUrl: a.LogsURL,
	}
}

func fromArtifact(a service.Artifact) httpapi.Artifact {
	return httpapi.Artifact{
		Name: a.Name,
		Type: httpapi.ArtifactType(a.Type),
		Path: a.Path,
		Size: optStr(a.Size),
	}
}

// optArtifacts returns nil for an empty slice (the field is omitempty in the
// contract: a successful build lists its outputs at /artifacts, and only a
// failed/cancelled one reports partials here).
func optArtifacts(arts []service.Artifact) *[]httpapi.Artifact {
	if len(arts) == 0 {
		return nil
	}
	out := fromArtifacts(arts)
	return &out
}

func fromArtifacts(arts []service.Artifact) []httpapi.Artifact {
	out := make([]httpapi.Artifact, len(arts))
	for i, a := range arts {
		out[i] = fromArtifact(a)
	}
	return out
}

// fromResidual maps the service's teardown-residue warning onto the contract
// type. nil in, nil out — a build with no residue carries no warning.
func fromResidual(r *service.ResidualIssue) *httpapi.ResidualIssue {
	if r == nil {
		return nil
	}
	return &httpapi.ResidualIssue{
		Kind:   httpapi.ResidualIssueKind(r.Kind),
		Detail: r.Detail,
	}
}

func fromCancelAccepted(c *service.CancelAccepted) httpapi.CancelAccepted {
	return httpapi.CancelAccepted{
		BuildId:  c.BuildID,
		Status:   httpapi.CancelAcceptedStatus(c.Status),
		Residual: fromResidual(c.Residual),
	}
}

func fromArtifactList(l *service.ArtifactList) httpapi.ArtifactList {
	return httpapi.ArtifactList{
		BuildId:   l.BuildID,
		Status:    httpapi.BuildStatus(l.Status),
		Artifacts: fromArtifacts(l.Artifacts),
	}
}

func fromBuildDetails(d *service.BuildDetails) httpapi.BuildDetails {
	return httpapi.BuildDetails{
		BuildId:      d.BuildID,
		Status:       httpapi.BuildStatus(d.Status),
		Command:      d.Command,
		Template:     d.Template,
		TemplateUrl:  d.TemplateURL,
		TemplatePath: optStr(d.TemplatePath),
		WorkDir:      d.WorkDir,
		CacheDir:     d.CacheDir,
		Summary:      fromSummary(d.Summary),
		HasLogFile:   d.HasLogFile,
		ErrMsg:       optStr(d.ErrMsg),
		Artifacts:    optArtifacts(d.Artifacts),
		Residual:     fromResidual(d.Residual),
	}
}

func fromHistory(items []service.HistoryItem, serverTime time.Time) httpapi.BuildList {
	out := httpapi.BuildList{
		Builds:     make([]httpapi.HistoryItem, len(items)),
		ServerTime: serverTime.UTC().Truncate(time.Millisecond),
	}
	for i, it := range items {
		out.Builds[i] = httpapi.HistoryItem{
			Id:        it.ID,
			Status:    httpapi.BuildStatus(it.Status),
			Template:  it.Template,
			CreatedAt: it.CreatedAt,
			Summary:   fromSummary(it.Summary),
		}
	}
	return out
}
