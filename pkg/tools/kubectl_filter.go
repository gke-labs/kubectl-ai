// Copyright 2025 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tools

import (
	"path"
	"strings"

	"k8s.io/klog/v2"
	"mvdan.cc/sh/v3/syntax"
)

// Package-level constants for kubectl operations
var (
	readOnlyOps = map[string]bool{
		"get": true, "describe": true, "explain": true, "top": true,
		"logs": true, "api-resources": true, "api-versions": true,
		"version": true, "cluster-info": true,
		"wait": true, "diff": true, "kustomize": true,
		"help": true, "options": true,
		"completion": true, "convert": true, "events": true,
		"port-forward": true, "can-i": true, "whoami": true,
	}

	writeOps = map[string]bool{
		"create": true, "apply": true, "edit": true, "delete": true,
		"patch": true, "replace": true, "scale": true, "autoscale": true,
		"expose": true, "run": true, "exec": true, "set": true,
		"label": true, "annotate": true, "taint": true, "drain": true,
		"cordon": true, "uncordon": true, "debug": true, "attach": true,
		"cp": true, "reconcile": true, "approve": true, "deny": true,
		"certificate": true,
	}

	readOnlySubOps = map[string]map[string]bool{
		"auth": {
			"can-i":  true,
			"whoami": true,
		},
		"config": {
			"current-context": true,
			"get-clusters":    true,
			"get-contexts":    true,
			"get-users":       true,
			"view":            true,
		},
		"rollout": {
			"history": true,
			"status":  true,
		},
	}

	writeSubOps = map[string]map[string]bool{
		"auth": {
			"reconcile": true,
		},
		"config": {
			"delete-cluster":  true,
			"delete-context":  true,
			"delete-user":     true,
			"rename-context":  true,
			"set":             true,
			"set-cluster":     true,
			"set-context":     true,
			"set-credentials": true,
			"unset":           true,
			"use-context":     true,
		},
		"rollout": {
			"pause":   true,
			"restart": true,
			"resume":  true,
			"undo":    true,
		},
	}

	// disallowedReadOnlyFlags are kubectl global flags that can execute local
	// helpers (e.g., kubeconfig exec credential plugins), override target API
	// endpoints/credentials, or alter local cache paths. When present before "--",
	// the command must not be auto-approved as read-only.
	disallowedReadOnlyFlags = map[string]bool{
		"--kubeconfig":            true,
		"--server":                true,
		"-s":                      true,
		"--token":                 true,
		"--client-certificate":    true,
		"--client-key":            true,
		"--certificate-authority": true,
		"--tls-server-name":       true,
		"--plugin-config":         true,
		"--cache-dir":             true,
	}

	// disallowedKustomizeFlags can enable external plugins or Helm execution.
	disallowedKustomizeFlags = map[string]bool{
		"--enable-alpha-plugins": true,
		"--enable-helm":          true,
		"--enable-exec":          true,
	}
)

// KubectlModifiesResource analyzes a kubectl command to determine if it modifies resources
func kubectlModifiesResource(command string) string {
	parser := syntax.NewParser()
	file, err := parser.Parse(strings.NewReader(command), "")
	if err != nil {
		klog.Errorf("Failed to parse kubectl command: %v, command: %q", err, command)
		return "unknown"
	}

	hasReadCommand := false
	foundWrite := false
	hasRedirect := false
	numCmds := 0

	// Single pass through all command calls
	syntax.Walk(file, func(node syntax.Node) bool {
		if _, ok := node.(*syntax.Redirect); ok {
			hasRedirect = true
			return false
		}
		if call, ok := node.(*syntax.CallExpr); ok {
			result := analyzeCall(call)

			// If we find any write operation, mark it and stop
			if result == "yes" {
				foundWrite = true
				return false // Stop walking
			}

			// Track if we found any read operations
			if result == "no" {
				hasReadCommand = true
			}
			numCmds++
			if numCmds > 1 {
				return false // Stop walking if more then one command is found
			}
		}
		return true
	})

	if hasRedirect {
		klog.Infof("KubectlModifiesResource result: unknown for command: %q, shell redirection found", command)
		return "unknown"
	}

	if numCmds > 1 {
		// if it's a composite bash command, we should err on the side of caution and return unknown
		// to prevent exfilteration attacks https://simonwillison.net/2025/Jun/16/the-lethal-trifecta/
		klog.Infof("KubectlModifiesResource result: unknown for command: %q, multiple commands (%d) found", command, numCmds)
		return "unknown"
	}

	// Return results based on what we found
	if foundWrite {
		klog.Infof("KubectlModifiesResource result: yes (write operation found) for command: %q", command)
		return "yes"
	}

	if hasReadCommand {
		klog.Infof("KubectlModifiesResource result: no (read-only) for command: %q", command)
		return "no"
	}

	// Default to unknown if no recognized kubectl commands found
	klog.Infof("KubectlModifiesResource result: unknown for command: %q", command)
	return "unknown"
}

func analyzeCall(call *syntax.CallExpr) string {
	if call == nil || len(call.Args) == 0 {
		klog.Warning("analyzeCall: call is nil or has no args")
		return "unknown"
	}

	// Reject inline environment assignments (e.g. KUBECONFIG=..., KUBECTL_EXTERNAL_DIFF=...,
	// PATH=..., LD_PRELOAD=...) because they can execute arbitrary helpers or redirect credentials.
	if len(call.Assigns) > 0 {
		klog.Warningf("analyzeCall: rejecting inline env assignments before command")
		return "unknown"
	}

	// Extract command name strictly from static literal/quoted parts; reject dynamic
	// shell expansions (e.g. ${KUBECTL:-kubectl}) that can resolve differently at runtime.
	firstArg, ok := staticWordValue(call.Args[0])
	if !ok || firstArg == "" {
		klog.Warning("analyzeCall: command name contains dynamic expansion or is empty")
		return "unknown"
	}

	// Match exact kubectl binary basename (OS-agnostic) rather than substring matching.
	if !isKubectlBinary(firstArg) {
		klog.V(2).Infof("analyzeCall: first arg is not kubectl binary: %q", firstArg)
		return "unknown"
	}

	// Extract remaining arguments.
	args := make([]string, 0, len(call.Args))
	args = append(args, firstArg)
	for _, arg := range call.Args[1:] {
		lit := arg.Lit()
		if lit == "" {
			var sb strings.Builder
			syntax.NewPrinter().Print(&sb, arg)
			lit = strings.Trim(sb.String(), "'\"")
		}
		if lit != "" {
			args = append(args, lit)
		}
	}

	klog.V(2).Infof("analyzeCall: found kubectl: %q", firstArg)

	// Check for boolean or spaced key-value flags before the verb
	for _, arg := range args[1:] {
		if !strings.HasPrefix(arg, "-") {
			break
		}
		// If flag does not contain '=', it's boolean or spaced key-value
		if !strings.Contains(arg, "=") {
			klog.Warningf("analyzeCall: boolean or spaced key-value flag before verb: %q", arg)
			return "unknown"
		}
	}

	// Parse kubectl arguments to extract verb, subverb, and flags
	verb, subVerb, hasDryRun := parseKubectlArgs(args[1:])
	if verb == "" {
		klog.Warningf("analyzeCall: no verb found after kubectl in args: %v", args)
		return "unknown"
	}

	// Check standard operations - write operations first (prioritize immediate detection)
	if (writeOps[verb] || writeSubOps[verb][subVerb]) && !hasDryRun {
		klog.V(1).Infof("analyzeCall: write op for verb=%q subVerb=%q", verb, subVerb)
		return "yes"
	}

	// Do not auto-approve commands that override credentials, API endpoint, cache path,
	// or enable kustomize plugins/helm.
	if hasDisallowedReadOnlyFlag(args[1:], verb) {
		klog.Warningf("analyzeCall: disallowed flag for read-only auto-approval in args: %v", args)
		return "unknown"
	}

	// Check read-only operations or dry-run write operations
	if (readOnlyOps[verb] || readOnlySubOps[verb][subVerb]) || ((writeOps[verb] || writeSubOps[verb][subVerb]) && hasDryRun) {
		klog.V(1).Infof("analyzeCall: read op for verb=%q subVerb=%q (dry-run=%v)", verb, subVerb, hasDryRun)
		return "no"
	}

	klog.V(1).Infof("analyzeCall: unknown op for verb=%q subVerb=%q", verb, subVerb)
	return "unknown"
}

// staticWordValue returns the unquoted string value of w if and only if every
// part is a static literal (plain or single/double-quoted text without expansions).
func staticWordValue(w *syntax.Word) (string, bool) {
	if w == nil || len(w.Parts) == 0 {
		return "", false
	}
	var sb strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			sb.WriteString(p.Value)
		case *syntax.SglQuoted:
			sb.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				lit, ok := dp.(*syntax.Lit)
				if !ok {
					return "", false
				}
				sb.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return sb.String(), true
}

func isKubectlBinary(cmd string) bool {
	base := path.Base(strings.ReplaceAll(cmd, "\\", "/"))
	return base == "kubectl" || base == "kubectl.exe"
}

func hasDisallowedReadOnlyFlag(args []string, verb string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		flagName := arg
		if k, _, ok := strings.Cut(arg, "="); ok {
			flagName = k
		}
		if disallowedReadOnlyFlags[flagName] {
			return true
		}
		if verb == "kustomize" && disallowedKustomizeFlags[flagName] {
			return true
		}
	}
	return false
}

func isDryRunValue(val string) bool {
	return val == "client" || val == "server"
}

// parseKubectlArgs extracts verb, subverb, and dry-run flag from kubectl arguments
func parseKubectlArgs(args []string) (verb, subVerb string, hasDryRun bool) {
	dryRunCount := 0
	dryRunValid := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--dry-run" {
			dryRunCount++
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				dryRunValid = isDryRunValue(args[i])
			} else {
				dryRunValid = false
			}
			continue
		}
		if val, ok := strings.CutPrefix(arg, "--dry-run="); ok {
			dryRunCount++
			dryRunValid = isDryRunValue(val)
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			if verb == "" {
				verb = arg
			} else if subVerb == "" {
				subVerb = arg
			}
		}
	}
	return verb, subVerb, dryRunCount == 1 && dryRunValid
}
