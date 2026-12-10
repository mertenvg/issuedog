// Package node is the v2 node model (docs/v2/nodes.md, docs/v2/record.md):
// an issue's state record, the summary comment that holds it, and the events
// on the issue's thread that the daemon hasn't handled yet.
//
// Everything here is plain data and pure functions over what the GitHub
// client read. Nothing in this package calls GitHub.
package node
