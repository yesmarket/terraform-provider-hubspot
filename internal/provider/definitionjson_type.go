// Copyright (c) terraform-provider-hubspot authors
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/attr/xattr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// definitionJSONType holds an Automation Workflows API definition as JSON.
// Like flowJSONType it ignores server-injected fields, and additionally the
// order of `actions`: HubSpot returns them sorted by id, and the graph is
// defined by startActionId and nextId, not by position.
type definitionJSONType struct {
	basetypes.StringType
}

var _ basetypes.StringTypable = definitionJSONType{}

func (t definitionJSONType) Equal(o attr.Type) bool {
	other, ok := o.(definitionJSONType)
	return ok && t.StringType.Equal(other.StringType)
}

func (t definitionJSONType) String() string { return "definitionJSONType" }

func (t definitionJSONType) ValueFromString(_ context.Context, in basetypes.StringValue) (basetypes.StringValuable, diag.Diagnostics) {
	return definitionJSONValue{StringValue: in}, nil
}

func (t definitionJSONType) ValueFromTerraform(ctx context.Context, in tftypes.Value) (attr.Value, error) {
	v, err := t.StringType.ValueFromTerraform(ctx, in)
	if err != nil {
		return nil, err
	}
	sv, ok := v.(basetypes.StringValue)
	if !ok {
		return nil, fmt.Errorf("unexpected value type %T from StringType.ValueFromTerraform", v)
	}
	return definitionJSONValue{StringValue: sv}, nil
}

func (t definitionJSONType) ValueType(context.Context) attr.Value { return definitionJSONValue{} }

type definitionJSONValue struct {
	basetypes.StringValue
}

var (
	_ basetypes.StringValuableWithSemanticEquals = definitionJSONValue{}
	_ xattr.ValidateableAttribute                = definitionJSONValue{}
)

func (v definitionJSONValue) Type(context.Context) attr.Type { return definitionJSONType{} }

func (v definitionJSONValue) Equal(o attr.Value) bool {
	other, ok := o.(definitionJSONValue)
	return ok && v.StringValue.Equal(other.StringValue)
}

func (v definitionJSONValue) ValidateAttribute(_ context.Context, req xattr.ValidateAttributeRequest, resp *xattr.ValidateAttributeResponse) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(v.ValueString()), &m); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid definition JSON",
			"definition_json must be a JSON object: "+err.Error())
	}
}

func (v definitionJSONValue) StringSemanticEquals(_ context.Context, newValuable basetypes.StringValuable) (bool, diag.Diagnostics) {
	var diags diag.Diagnostics
	newValue, ok := newValuable.(definitionJSONValue)
	if !ok {
		diags.AddError("Semantic Equality Check Error",
			fmt.Sprintf("expected definitionJSONValue but got %T. This is a bug in the provider.", newValuable))
		return false, diags
	}
	a, errA := normalizeDefinition(v.ValueString())
	b, errB := normalizeDefinition(newValue.ValueString())
	if errA != nil || errB != nil {
		return false, diags
	}
	return jsonSubset(a, b) || jsonSubset(b, a), diags
}

// normalizeDefinition parses a definition and orders its actions by id.
func normalizeDefinition(s string) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, err
	}
	if actions, ok := m["actions"].([]any); ok {
		id := func(v any) string {
			a, _ := v.(map[string]any)
			s, _ := a["id"].(string)
			return s
		}
		slices.SortStableFunc(actions, func(a, b any) int { return strings.Compare(id(a), id(b)) })
	}
	return m, nil
}
