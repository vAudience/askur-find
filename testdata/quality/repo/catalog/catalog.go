// Package catalog knows which seed packets the library holds.
package catalog

import (
	"errors"
	"sort"
	"strings"
)

// ErrUnknownPacket is returned for a packet number nobody registered.
var ErrUnknownPacket = errors.New("unknown seed packet")

// Packet is one envelope of seed on the shelf.
type Packet struct {
	Number  string
	Species string
	Variety string
	Year    int // harvest year
	OnShelf bool
}

// Catalog is the list of all packets.
type Catalog struct {
	packets map[string]*Packet
}

// Register adds a packet; a second one with the same number replaces it.
func (c *Catalog) Register(p Packet) {
	if c.packets == nil {
		c.packets = map[string]*Packet{}
	}
	p.OnShelf = true
	c.packets[p.Number] = &p
}

// Lookup returns the packet with this number.
func (c *Catalog) Lookup(number string) (*Packet, error) {
	p, ok := c.packets[strings.ToUpper(number)]
	if !ok {
		return nil, ErrUnknownPacket
	}
	return p, nil
}

// BySpecies lists the packets of one species, oldest harvest first, so that
// old seed is handed out before it loses its vigour.
func (c *Catalog) BySpecies(species string) []*Packet {
	var out []*Packet
	for _, p := range c.packets {
		if strings.EqualFold(p.Species, species) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Year < out[j].Year })
	return out
}
