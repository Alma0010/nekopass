package protocol

import (
	"google.golang.org/protobuf/reflect/protoreflect"
	"testing"
)

func TestForkControlFieldCompatibility(t *testing.T) {
	cases := []struct {
		desc   protoreflect.MessageDescriptor
		name   protoreflect.Name
		number protoreflect.FieldNumber
	}{
		{(&AgentMessage{}).ProtoReflect().Descriptor(), "update_download_base_supported", 18},
		{(&AgentMessage{}).ProtoReflect().Descriptor(), "uninstall_supported", 19},
		{(&AgentMessage{}).ProtoReflect().Descriptor(), "rule_diagnostic", 20},
		{(&ControlMessage{}).ProtoReflect().Descriptor(), "uninstall_ticket", 11},
		{(&ControlMessage{}).ProtoReflect().Descriptor(), "rule_diagnostic", 12},
		{(&NodeConfig{}).ProtoReflect().Descriptor(), "report_group_public_ip", 34},
	}
	for _, c := range cases {
		field := c.desc.Fields().ByName(c.name)
		if field == nil || field.Number() != c.number {
			t.Errorf("%s.%s has wrong wire number", c.desc.Name(), c.name)
		}
	}
	if RuleDiagnosticVersion <= 38 || CurrentVersion < RuleDiagnosticVersion {
		t.Fatal("fork diagnostics must not be sent to conflicting upstream agents")
	}
}
