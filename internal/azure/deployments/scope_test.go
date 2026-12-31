package deployments

import (
	"reflect"
	"testing"
)

func TestWhereAResourceOfATemplateGoes(t *testing.T) {
	const sub = "/subscriptions/00000000-0000-0000-0000-000000000000"
	const lock, nested = "Microsoft.Authorization/locks", "Microsoft.Resources/deployments"
	for _, c := range []struct {
		name string
		res  map[string]any
		want string
	}{
		{"nothing said", map[string]any{"type": lock}, sub + "/resourceGroups/rg1/providers/" + lock + "/n"},
		{"scope as Bicep writes it", map[string]any{"type": lock, "scope": "[format('Microsoft.Network/virtualNetworks/{0}', 'v')]"},
			sub + "/resourceGroups/rg1/providers/Microsoft.Network/virtualNetworks/v/providers/" + lock + "/n"},
		{"scope as an id", map[string]any{"type": lock, "scope": "[resourceId('Microsoft.Network/virtualNetworks', 'v')]"},
			sub + "/resourceGroups/rg1/providers/Microsoft.Network/virtualNetworks/v/providers/" + lock + "/n"},
		{"another group", map[string]any{"type": nested, "resourceGroup": "[concat('o', 'ther')]"}, sub + "/resourceGroups/other/providers/" + nested + "/n"},
		{"another subscription and group", map[string]any{"type": nested, "subscriptionId": "s2", "resourceGroup": "g"}, "/subscriptions/s2/resourceGroups/g/providers/" + nested + "/n"},
		{"the subscription", map[string]any{"type": nested, "subscriptionId": "[subscription().subscriptionId]"}, sub + "/providers/" + nested + "/n"},
		{"the tenant", map[string]any{"type": nested, "scope": "/"}, "/providers/" + nested + "/n"},
		{"a management group", map[string]any{"type": nested, "scope": "Microsoft.Management/managementGroups/mg"}, "/providers/Microsoft.Management/managementGroups/mg/providers/" + nested + "/n"},
	} {
		c.res["name"], c.res["apiVersion"] = "n", "2020-05-01"
		plan, err := Expand(map[string]any{"resources": []any{c.res}}, nil, testScope())
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if r := plan.Resources[0]; r.ID != c.want || r.Body["resourceGroup"] != nil || r.Body["subscriptionId"] != nil {
			t.Errorf("%s: %s, body %v; want %s", c.name, r.ID, r.Body, c.want)
		}
	}
}

func TestAnExtensionResourceComesAfterWhatItIsAbout(t *testing.T) {
	plan, err := Expand(map[string]any{"resources": []any{
		map[string]any{"type": "Microsoft.Authorization/locks", "name": "l", "scope": "Microsoft.Network/virtualNetworks/v"},
		map[string]any{"type": "Microsoft.Network/virtualNetworks", "name": "v"},
	}}, nil, testScope())
	if err != nil || plan.Resources[0].Name != "v" {
		t.Errorf("%v %v", plan, err)
	}
}

func TestAnInnerTemplateIsLeftAlone(t *testing.T) {
	inner := map[string]any{"parameters": map[string]any{"name": map[string]any{"type": "string"}},
		"resources": []any{map[string]any{"type": "a/b", "name": "[parameters('name')]"}}}
	nested := func(options map[string]any) map[string]any {
		p := map[string]any{"template": inner, "parameters": map[string]any{"name": map[string]any{"value": "[parameters('name')]"}}}
		if options != nil {
			p["expressionEvaluationOptions"] = options
		}
		return map[string]any{"type": typeNested, "name": "m", "properties": p}
	}
	outer := map[string]any{"name": map[string]any{"type": "string", "defaultValue": "outside"}}
	for _, how := range []map[string]any{{"scope": "inner"}, {"scope": "outer"}, nil} {
		plan, err := Expand(map[string]any{"parameters": outer, "resources": []any{nested(how)}}, nil, testScope())
		if err != nil {
			t.Fatal(err)
		}
		r := plan.Resources[0]
		p := r.Body["properties"].(map[string]any)
		if got := p["parameters"].(map[string]any)["name"].(map[string]any)["value"]; got != "outside" {
			t.Errorf("%v: the parameter is %v", how, got)
		}
		if how["scope"] == "inner" {
			if !reflect.DeepEqual(r.Inner, inner) || p["template"] != nil {
				t.Errorf("inner = %v, template %v", r.Inner, p["template"])
			}
		} else if r.Inner != nil || p["template"].(map[string]any)["resources"].([]any)[0].(map[string]any)["name"] != "outside" {
			t.Errorf("%v: %v", how, p["template"])
		}
	}
}
