package deployments

import (
	"fmt"
	"strings"
)

// Where one resource of a template goes. Most go where the template does. An
// extension resource names what it is about in `scope`, a lock on a network for
// one; and a nested deployment names another group, subscription or scope,
// which is what a Bicep module with a scope compiles to. The keys are of
// learn.microsoft.com/azure/azure-resource-manager/templates/deploy-to-resource-
// group and scope-extension-resources.

const typeNested = "Microsoft.Resources/deployments"

// baseOf is what a resource's id hangs off.
func (s *Scope) baseOf(typ string, res map[string]any) (string, error) {
	field := func(name string) (string, error) {
		v, ok := lookup(res, name)
		if !ok || v == nil {
			return "", nil
		}
		out, err := EvaluateDeep(v, s)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return strings.TrimSuffix(toString(out), "/"), nil
	}
	if raw, ok := lookup(res, "scope"); ok && raw != nil {
		scope, err := field("scope")
		switch {
		case err != nil:
			return "", err
		case scope == "" || strings.HasPrefix(scope, "/"):
			return scope, nil // "/" is the tenant
		case strings.HasPrefix(strings.ToLower(scope), "microsoft.management/managementgroups/"):
			return "/providers/" + scope, nil
		}
		// Microsoft.Network/virtualNetworks/v, of the deployment's own scope.
		return s.DeploymentBaseID() + "/providers/" + scope, nil
	}
	if !strings.EqualFold(typ, typeNested) {
		return s.DeploymentBaseID(), nil
	}
	sub, err := field("subscriptionId")
	if err != nil {
		return "", err
	}
	group, err := field("resourceGroup")
	if err != nil {
		return "", err
	}
	switch {
	case sub == "" && group == "":
		return s.DeploymentBaseID(), nil
	case sub == "":
		sub = s.SubscriptionID
	}
	if group == "" {
		return "/subscriptions/" + sub, nil
	}
	return "/subscriptions/" + sub + "/resourceGroups/" + group, nil
}

// takeInner takes a nested template out of a resource, when it is to be
// evaluated with its own parameters and variables and not with those of the
// template around it. Every Bicep module is one of these. It answers the
// resource without it.
func takeInner(res map[string]any) (without map[string]any, inner any) {
	if !strings.EqualFold(toString(res["type"]), typeNested) {
		return res, nil
	}
	props, _ := res["properties"].(map[string]any)
	how, _ := lookup(props, "expressionEvaluationOptions")
	options, _ := how.(map[string]any)
	if scope, _ := lookup(options, "scope"); !strings.EqualFold(toString(scope), "inner") || props["template"] == nil {
		return res, nil
	}
	without, kept := map[string]any{}, map[string]any{}
	for k, v := range res {
		without[k] = v
	}
	for k, v := range props {
		if k != "template" {
			kept[k] = v
		}
	}
	without["properties"] = kept
	return without, props["template"]
}
