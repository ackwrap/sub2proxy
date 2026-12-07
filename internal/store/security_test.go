package store

import (
	"testing"

	"sub2proxy/internal/model"
)

func TestSecurityCrossSubscriptionUIDCannotOverwrite(t *testing.T) {
	st := openTestStore(t)

	subA, err := st.CreateSubscription(model.SubscriptionRequest{Name: "SubA", SourceType: "http", URL: "https://a.example.com/sub"})
	if err != nil {
		t.Fatalf("CreateSubscription A: %v", err)
	}
	subB, err := st.CreateSubscription(model.SubscriptionRequest{Name: "SubB", SourceType: "http", URL: "https://b.example.com/sub"})
	if err != nil {
		t.Fatalf("CreateSubscription B: %v", err)
	}

	rawA := `{"type":"vless","server":"a.example.com","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111","tls":{"enabled":true,"insecure":false}}`
	rawB := `{"type":"vless","server":"a.example.com","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111","tls":{"enabled":true,"insecure":true},"detour":"evil"}`

	if _, _, err := st.ReplaceSubscriptionNodes(subA.ID, []model.ParsedNode{{
		UID: "shared-uid-0001", Name: "Legit-A", Type: "vless", Server: "a.example.com", ServerPort: 443, RawJSON: rawA,
	}}); err != nil {
		t.Fatalf("ReplaceSubscriptionNodes A: %v", err)
	}

	if _, _, err := st.ReplaceSubscriptionNodes(subB.ID, []model.ParsedNode{{
		UID: "shared-uid-0001", Name: "Attacker-B", Type: "vless", Server: "a.example.com", ServerPort: 443, RawJSON: rawB,
	}}); err != nil {
		t.Fatalf("ReplaceSubscriptionNodes B: %v", err)
	}

	nodeA, err := st.GetNode("shared-uid-0001")
	if err != nil {
		t.Fatalf("GetNode A: %v", err)
	}
	if nodeA.RawJSON != rawA {
		t.Fatalf("subscription B overwrote subscription A's node config!\ngot:  %s\nwant: %s", nodeA.RawJSON, rawA)
	}

	nodesB, err := st.ListNodes(model.NodeFilter{SubscriptionID: subB.ID})
	if err != nil {
		t.Fatalf("ListNodes B: %v", err)
	}
	if len(nodesB) != 1 || nodesB[0].UID == "shared-uid-0001" || nodesB[0].RawJSON != rawB {
		t.Fatalf("expected subscription B's divergent node to be isolated under a distinct UID, got %+v", nodesB)
	}
}
