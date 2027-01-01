package lane

// `lane version [--machine M] [--json]` (#650): the forwarding interface a machine's lane speaks and the features it
// gives, this machine's or a saved machine's, from a forwarded status bound to its own request.

import (
	"fmt"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

// classVerbsFeature is ClassInterface's feature: a start with a role carries its class as a verb (#649).
const classVerbsFeature = "class_verbs"

// interfaceFeatures are the features a lane of interface iface gives, each from its own constant.
func interfaceFeatures(iface int64) []any {
	features := []any{}
	if iface >= PanelSeatInterface {
		features = append(features, panelSeatKey)
	}
	if iface >= ClassInterface {
		features = append(features, classVerbsFeature) // a role's class is a verb on the wire (#649)
	}
	return features
}

// remoteInterface is the forwarding interface machine's lane speaks: a read-only `status --json` forwarded at
// ForwardInterfaceFloor, so a machine one version behind answers too; only a trailer bound to this call's nonce
// (Call drops any other, but for a refusal of the interface or the envelope), that refused nothing, exited 0 and names
// an integer interface is an answer.
func remoteInterface(machine string) (string, int64, error) {
	target, err := Resolve(machine)
	if err != nil {
		return "", 0, err
	}
	command := NewCommand("status", "--json")
	command.Interface = ForwardInterfaceFloor
	answer, err := Call(target, command, CallOptions{Timeout: ShortS()})
	if err != nil {
		return "", 0, err
	}
	iface, ok := trailerInterface(answer)
	if refused := answer.Refused(); refused != "" || answer.Code != 0 || !ok || !answer.Trailer.Has("nonce") {
		return "", 0, Fail("%s gave no answer of its own to a read-only status (exit %d%s): its interface is unknown",
			target.Label, answer.Code, orDefault(withPrefix("; ", orDefault(refused, LastError(answer))), ""))
	}
	return target.Label, iface, nil
}

// trailerInterface is the forwarding interface an answer's trailer names; false when it names no integer.
func trailerInterface(answer *Answer) (int64, bool) {
	value := answer.Trailer.Value("interface")
	if _, isBool := value.(bool); isBool {
		return 0, false
	}
	return jsonvalue.Int(value)
}

func withPrefix(prefix, text string) string {
	if text == "" {
		return ""
	}
	return prefix + text
}

// VersionMain is `lane version`.
func VersionMain(machine string, asJSON bool) (int, error) {
	label, iface := ThisMachine(), int64(ForwardInterface())
	if machine != "" {
		var err error
		if label, iface, err = remoteInterface(machine); err != nil {
			return 0, err
		}
	}
	features := interfaceFeatures(iface)
	if asJSON {
		fmt.Fprintln(stdout, jsonvalue.Dump(jsonvalue.NewObject("machine", label, "interface", iface, "features",
			features)))
		return 0, nil
	}
	named := "none"
	if len(features) > 0 {
		named = jsonvalue.Str(features[0])
		for _, feature := range features[1:] {
			named += ", " + jsonvalue.Str(feature)
		}
	}
	fmt.Fprintf(stdout, "%s: forwarding interface %d; features: %s\n", label, iface, named)
	return 0, nil
}
