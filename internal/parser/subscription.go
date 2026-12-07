package parser

import (
	"sub2proxy/internal/model"
	"sub2proxy/internal/nodeidentity"
)

func ParseSubscriptionNodes(body []byte) ([]model.ParsedNode, error) {
	var nodes []model.ParsedNode
	if parsed := parseSingboxJSON(body); len(parsed) > 0 {
		nodes = parsed
	} else if parsed := parseClashYAML(body); len(parsed) > 0 {
		nodes = parsed
	} else {
		nodes = parseURIList(string(body))
	}
	for i := range nodes {
		nodes[i].UID = nodeidentity.StableUID(nodes[i])
	}
	return nodes, nil
}
