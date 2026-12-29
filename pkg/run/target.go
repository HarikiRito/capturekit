package run

import (
	"errors"
	"fmt"
)

// node is the part of a `capture sim ui --json` element that locating needs.
type node struct {
	Text      string `json:"text"`
	Desc      string `json:"desc"`
	Clickable bool   `json:"clickable"`
	Left      int    `json:"left"`
	Top       int    `json:"top"`
	Right     int    `json:"right"`
	Bottom    int    `json:"bottom"`
}

type rect struct{ left, top, right, bottom int }

func (n node) rect() rect { return rect{n.Left, n.Top, n.Right, n.Bottom} }

func (r rect) area() int          { return max(0, r.right-r.left) * max(0, r.bottom-r.top) }
func (r rect) center() (x, y int) { return (r.left + r.right) / 2, (r.top + r.bottom) / 2 }
func (r rect) contains(o rect) bool {
	return r.left <= o.left && r.top <= o.top && r.right >= o.right && r.bottom >= o.bottom
}

func (r rect) union(o rect) rect {
	return rect{min(r.left, o.left), min(r.top, o.top), max(r.right, o.right), max(r.bottom, o.bottom)}
}

var errNotFound = errors.New("not on screen")

// find locates t. It never guesses: several matches are an error, not a pick.
func find(nodes []node, t Target) (rect, error) {
	switch {
	case t.Point != nil:
		return rect{t.Point[0], t.Point[1], t.Point[0], t.Point[1]}, nil
	case t.Rect != nil:
		return rect{t.Rect[0], t.Rect[1], t.Rect[0] + t.Rect[2], t.Rect[1] + t.Rect[3]}, nil
	case t.Text != "":
		n, err := findText(nodes, t.Text)
		return n.rect(), err
	}
	label, err := findText(nodes, t.Row+t.Below)
	if err != nil {
		return rect{}, err
	}
	l := label.rect()
	var best rect
	for _, n := range nodes {
		c := n.rect()
		if !n.Clickable || c.area() == 0 {
			continue
		}
		switch {
		case t.Row != "":
			if c.contains(l) && (best.area() == 0 || c.area() < best.area()) {
				best = c
			}
		case c.top >= l.bottom && c.left < l.right && c.right > l.left:
			if best.area() == 0 || c.top < best.top {
				best = c
			}
		}
	}
	if best.area() == 0 {
		return rect{}, fmt.Errorf("%s: %w", t, errNotFound)
	}
	return best, nil
}

// findText returns the one element labeled s. A button and the label inside it count as one: the button.
func findText(nodes []node, s string) (node, error) {
	var hits []node
	for _, n := range nodes {
		if (n.Text != s && n.Desc != s) || n.rect().area() == 0 {
			continue
		}
		dup := false
		for i, h := range hits {
			if h.rect().contains(n.rect()) || n.rect().contains(h.rect()) {
				dup = true
				if n.Clickable && !h.Clickable || n.Clickable == h.Clickable && n.rect().area() > h.rect().area() {
					hits[i] = n
				}
				break
			}
		}
		if !dup {
			hits = append(hits, n)
		}
	}
	switch len(hits) {
	case 0:
		return node{}, fmt.Errorf("%q: %w", s, errNotFound)
	case 1:
		return hits[0], nil
	}
	return node{}, fmt.Errorf("%q matches %d elements; use row, below or coordinates", s, len(hits))
}

func (t Target) String() string {
	switch {
	case t.Text != "":
		return fmt.Sprintf("%q", t.Text)
	case t.Row != "":
		return fmt.Sprintf("row %q", t.Row)
	case t.Below != "":
		return fmt.Sprintf("field below %q", t.Below)
	case t.Rect != nil:
		return fmt.Sprintf("rect %v", t.Rect)
	}
	return fmt.Sprintf("point %v", t.Point)
}

// frame maps screen units to screenshot pixels.
type frame struct{ screenW, screenH, imageW, imageH, cropTop int }

func (f frame) px(v int) int { return v * f.imageW / f.screenW }

// pixels pads r and returns it as x,y,w,h in the image, kept inside the visible part.
func (f frame) pixels(r rect, pad int) ([]int, error) {
	left, top := max(0, f.px(r.left-pad)), max(f.px(f.cropTop), f.px(r.top-pad))
	right, bottom := min(f.imageW, f.px(r.right+pad)), min(f.imageH, f.px(r.bottom+pad))
	if right <= left || bottom <= top {
		return nil, errors.New("box is outside the visible screen")
	}
	return []int{left, top, right - left, bottom - top}, nil
}
