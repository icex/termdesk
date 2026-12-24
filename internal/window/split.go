package window

import (
	"fmt"
	"math"
	"strings"

	"github.com/icex/termdesk/pkg/geometry"
)

// MinPaneSize is the minimum width or height for a pane in cells.
const MinPaneSize = 5

// SplitDir indicates the axis of a split.
type SplitDir int

const (
	SplitHorizontal SplitDir = iota // left | right (vertical divider line)
	SplitVertical                   // top / bottom (horizontal divider line)
)

// SplitNode is a binary tree node for recursive split layouts.
// Leaf nodes have TermID set and nil Children.
// Internal nodes have two children and a ratio.
type SplitNode struct {
	Dir      SplitDir      // meaningful only for internal nodes
	Ratio    float64       // 0.0..1.0 — fraction of space for Children[0]
	Children [2]*SplitNode // [0]=left/top, [1]=right/bottom; nil for leaves
	TermID   string        // terminal ID for leaf nodes (empty for internal)
}

// PaneRect maps a leaf terminal ID to its screen rectangle.
type PaneRect struct {
	TermID string
	Rect   geometry.Rect
}

// Separator describes a 1-cell divider line between two panes.
type Separator struct {
	Rect geometry.Rect
	Dir  SplitDir      // direction of the split that created this separator
	Node *SplitNode    // the internal node owning this separator
	Area geometry.Rect // the area this node divides
}

// IsLeaf returns true if this node is a leaf (has a terminal, no children).
func (n *SplitNode) IsLeaf() bool {
	return n.Children[0] == nil
}

// PaneCount returns the number of leaf nodes (terminal panes).
func (n *SplitNode) PaneCount() int {
	if n.IsLeaf() {
		return 1
	}
	return n.Children[0].PaneCount() + n.Children[1].PaneCount()
}

// AllTermIDs collects all leaf terminal IDs in tree order (left/top first).
func (n *SplitNode) AllTermIDs() []string {
	if n.IsLeaf() {
		return []string{n.TermID}
	}
	ids := n.Children[0].AllTermIDs()
	ids = append(ids, n.Children[1].AllTermIDs()...)
	return ids
}

// FindLeaf searches the tree for a leaf with the given terminal ID.
func (n *SplitNode) FindLeaf(termID string) *SplitNode {
	if n.IsLeaf() {
		if n.TermID == termID {
			return n
		}
		return nil
	}
	if found := n.Children[0].FindLeaf(termID); found != nil {
		return found
	}
	return n.Children[1].FindLeaf(termID)
}

// FindParent returns the parent node of the leaf with the given terminal ID,
// or nil if the leaf is the root or not found.
func (n *SplitNode) FindParent(termID string) *SplitNode {
	if n.IsLeaf() {
		return nil
	}
	for i := 0; i < 2; i++ {
		child := n.Children[i]
		if child.IsLeaf() && child.TermID == termID {
			return n
		}
		if found := child.FindParent(termID); found != nil {
			return found
		}
	}
	return nil
}

// minExtent returns the cells the tree needs along dir to give every pane MinPaneSize.
func (n *SplitNode) minExtent(dir SplitDir) int {
	if n.IsLeaf() {
		return MinPaneSize
	}
	first, second := n.Children[0].minExtent(dir), n.Children[1].minExtent(dir)
	if n.Dir == dir {
		return first + 1 + second
	}
	return max(first, second)
}

// MinSize returns the smallest area in which every pane gets MinPaneSize.
func (n *SplitNode) MinSize() (width, height int) {
	return n.minExtent(SplitHorizontal), n.minExtent(SplitVertical)
}

// firstLimits returns the smallest and largest size of the first child that
// keep every pane at MinPaneSize when the node divides size cells. There is
// none (lo > hi) when the panes do not fit.
func (n *SplitNode) firstLimits(size int) (lo, hi int) {
	return n.Children[0].minExtent(n.Dir), size - 1 - n.Children[1].minExtent(n.Dir)
}

// divide splits area into the first child, the 1-cell separator and the second child.
func (n *SplitNode) divide(area geometry.Rect) (first, sep, second geometry.Rect) {
	size := area.Width
	if n.Dir == SplitVertical {
		size = area.Height
	}
	lo, hi := n.firstLimits(size)
	if lo > hi {
		lo, hi = 1, size-2 // too small for that: only keep a cell for each side
	}
	pos := min(max(int(float64(size-1)*n.Ratio), lo), hi)

	first, sep, second = area, area, area
	if n.Dir == SplitHorizontal {
		// left | separator(1) | right
		first.Width = pos
		sep.X, sep.Width = area.X+pos, 1
		second.X, second.Width = area.X+pos+1, size-pos-1
	} else {
		// top / separator(1) / bottom
		first.Height = pos
		sep.Y, sep.Height = area.Y+pos, 1
		second.Y, second.Height = area.Y+pos+1, size-pos-1
	}
	return first, sep, second
}

// Layout computes the screen rectangle for each leaf pane within the given area.
func (n *SplitNode) Layout(area geometry.Rect) []PaneRect {
	if area.Width <= 0 || area.Height <= 0 {
		return nil
	}
	if n.IsLeaf() {
		return []PaneRect{{TermID: n.TermID, Rect: area}}
	}
	first, _, second := n.divide(area)
	return append(n.Children[0].Layout(first), n.Children[1].Layout(second)...)
}

// Separators computes the screen positions of all separator lines within the given area.
func (n *SplitNode) Separators(area geometry.Rect) []Separator {
	if area.Width <= 0 || area.Height <= 0 || n.IsLeaf() {
		return nil
	}
	first, sep, second := n.divide(area)
	seps := []Separator{{Rect: sep, Dir: n.Dir, Node: n, Area: area}}
	seps = append(seps, n.Children[0].Separators(first)...)
	return append(seps, n.Children[1].Separators(second)...)
}

// MoveSeparator moves the separator owned by node under p, as far as the
// minimum pane sizes allow. n is the root of the tree laid out in area.
func (n *SplitNode) MoveSeparator(node *SplitNode, p geometry.Point, area geometry.Rect) {
	for _, sep := range n.Separators(area) {
		if sep.Node != node {
			continue
		}
		pos, size := p.X-sep.Area.X, sep.Area.Width
		if node.Dir == SplitVertical {
			pos, size = p.Y-sep.Area.Y, sep.Area.Height
		}
		lo, hi := node.firstLimits(size)
		if lo > hi {
			return
		}
		// The half cell makes divide round to exactly this position.
		node.Ratio = (float64(min(max(pos, lo), hi)) + 0.5) / float64(size-1)
	}
}

// RemoveLeaf removes the leaf with the given terminal ID from the tree.
// Returns the new root (nil if tree becomes empty, or the surviving sibling
// if the parent had only two children).
func (n *SplitNode) RemoveLeaf(termID string) *SplitNode {
	if n.IsLeaf() {
		if n.TermID == termID {
			return nil
		}
		return n
	}
	// Check if either direct child is the target leaf
	for i := 0; i < 2; i++ {
		child := n.Children[i]
		if child.IsLeaf() && child.TermID == termID {
			// Return the other child (it replaces this node)
			return n.Children[1-i]
		}
	}
	// Recurse into children
	for i := 0; i < 2; i++ {
		if !n.Children[i].IsLeaf() {
			newChild := n.Children[i].RemoveLeaf(termID)
			if newChild != n.Children[i] {
				n.Children[i] = newChild
				if newChild == nil {
					return n.Children[1-i]
				}
				return n
			}
		}
	}
	return n
}

// ReplaceLeaf finds the leaf with oldTermID and replaces it with newNode.
// Returns true if the replacement was made.
func (n *SplitNode) ReplaceLeaf(oldTermID string, newNode *SplitNode) bool {
	if n.IsLeaf() {
		return false
	}
	for i := 0; i < 2; i++ {
		child := n.Children[i]
		if child.IsLeaf() && child.TermID == oldTermID {
			n.Children[i] = newNode
			return true
		}
		if child.ReplaceLeaf(oldTermID, newNode) {
			return true
		}
	}
	return false
}

// PaneRectForTerm returns the rectangle for a specific terminal ID, or empty rect if not found.
func (n *SplitNode) PaneRectForTerm(termID string, area geometry.Rect) geometry.Rect {
	for _, pr := range n.Layout(area) {
		if pr.TermID == termID {
			return pr.Rect
		}
	}
	return geometry.Rect{}
}

// EncodeSplitTree serializes a split tree to a compact string for workspace persistence.
// Format: "L:termID" for leaves, "S:dir:ratio child0 child1" for internal nodes.
// Pre-order traversal with space-separated tokens.
func EncodeSplitTree(n *SplitNode) string {
	if n == nil {
		return ""
	}
	if n.IsLeaf() {
		return "L:" + n.TermID
	}
	dir := "H"
	if n.Dir == SplitVertical {
		dir = "V"
	}
	return fmt.Sprintf("S:%s:%v %s %s", dir, n.Ratio,
		EncodeSplitTree(n.Children[0]), EncodeSplitTree(n.Children[1]))
}

// DecodeSplitTree deserializes a split tree from a string produced by EncodeSplitTree.
func DecodeSplitTree(s string) *SplitNode {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	tokens := strings.Fields(s)
	if len(tokens) > 127 {
		return nil
	}
	node, end := decodeSplitNode(tokens, 0)
	if end != len(tokens) {
		return nil
	}
	seen := map[string]bool{}
	var valid func(*SplitNode) bool
	valid = func(n *SplitNode) bool {
		if n == nil {
			return false
		}
		if n.IsLeaf() {
			if n.TermID == "" || seen[n.TermID] {
				return false
			}
			seen[n.TermID] = true
			return n.Children[1] == nil
		}
		return n.Ratio > 0 && n.Ratio < 1 && !math.IsNaN(n.Ratio) && valid(n.Children[0]) && valid(n.Children[1])
	}
	if !valid(node) {
		return nil
	}
	return node
}

func decodeSplitNode(tokens []string, idx int) (*SplitNode, int) {
	if idx >= len(tokens) {
		return nil, idx
	}
	token := tokens[idx]
	if strings.HasPrefix(token, "L:") {
		return &SplitNode{TermID: token[2:]}, idx + 1
	}
	if strings.HasPrefix(token, "S:") {
		parts := strings.SplitN(token, ":", 3)
		if len(parts) < 3 {
			return nil, idx + 1
		}
		dir := SplitHorizontal
		if parts[1] == "V" {
			dir = SplitVertical
		}
		ratio := 0.5
		fmt.Sscanf(parts[2], "%f", &ratio)
		child0, nextIdx := decodeSplitNode(tokens, idx+1)
		child1, nextIdx2 := decodeSplitNode(tokens, nextIdx)
		return &SplitNode{
			Dir:      dir,
			Ratio:    ratio,
			Children: [2]*SplitNode{child0, child1},
		}, nextIdx2
	}
	return nil, idx + 1
}

// Clone returns an independent tree, preserving divider ratios exactly.
func (n *SplitNode) Clone() *SplitNode {
	if n == nil {
		return nil
	}
	copy := *n
	copy.Children = [2]*SplitNode{n.Children[0].Clone(), n.Children[1].Clone()}
	return &copy
}
