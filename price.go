package printapi

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Ways to count a product.
const (
	Piece = "piece" // each piece
	Page  = "page"  // each page of each copy
	Area  = "area"  // each square meter
)

// Product [Public]: something the shop prints.
type Product struct {
	ID      string   `json:"id"`      // "cards"
	Name    string   `json:"name"`    // "Business cards"
	Unit    string   `json:"unit"`    // Piece (default) | Page | Area
	Sizes   []Size   `json:"sizes"`   // the first one is chosen at the start
	Max     [2]int64 `json:"max"`     // {3000, 1000}: the customer can type a size up to this, in mm; {0, 0} = only Sizes
	Prices  []Step   `json:"prices"`  // {1, 12}, {500, 9}: from 500 pieces 9 cents each
	Setup   int64    `json:"setup"`   // once for each order, in cents
	Minimum int64    `json:"minimum"` // lowest price of an order
	Bleed   int64    `json:"bleed"`   // 3 mm around the picture that are cut off
	DPI     int64    `json:"dpi"`     // 300 for things in the hand, 100 for banners; a lower file gets a warning
	Days    int      `json:"days"`    // until it is ready
	Options []Option `json:"options"`
	Amounts []int64  `json:"amounts"` // {100, 200, 500}: buttons for the quantity
}

// Size [Public]: a finished size in mm.
type Size struct {
	Name string `json:"name"` // "A4"
	W    int64  `json:"w"`
	H    int64  `json:"h"`
	Each int64  `json:"each"` // cents more for each unit
}

// Step [Public]: the price of one unit from a quantity on.
type Step struct {
	From int64 `json:"from"`
	Each int64 `json:"each"` // cents
}

// Option [Public]: something to choose; the first choice is chosen at the start.
type Option struct {
	ID      string   `json:"id"`   // "paper"
	Name    string   `json:"name"` // "Paper"
	Choices []Choice `json:"choices"`
}

// Choice [Public]: one choice and what it costs more.
type Choice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Each int64  `json:"each"` // cents for each unit
	Once int64  `json:"once"` // cents for each order
}

// Job [Public]: what the customer wants to print.
type Job struct {
	Product  string `json:"product" db:"product,size=50"`
	W        int64  `json:"w" db:"w"` // mm
	H        int64  `json:"h" db:"h"`
	Quantity int64  `json:"quantity" db:"quantity"`
	Pages    int64  `json:"pages" db:"pages"`              // only for Page
	Choices  string `json:"choices" db:"choices,size=500"` // "paper=matt sides=2"
	Rush     bool   `json:"rush" db:"rush"`
}

// Price [Public]: the price of a job.
type Price struct {
	Total   int64  `json:"total"`   // cents
	Rush    int64  `json:"rush"`    // the urgent part of it
	Due     string `json:"due"`     // "2026-12-31"
	Summary string `json:"summary"` // the job in words
}

const (
	maxQuantity = 100_000
	maxPages    = 5_000
	maxSide     = 50_000     // mm
	maxPrice    = 10_000_000 // of one unit or one extra, so that no sum gets too big
)

// checkProducts [Private]: finds mistakes in the products at the start.
func checkProducts(products []Product) error {
	seen := map[string]bool{}
	for _, p := range products {
		if p.ID == "" || p.Name == "" || seen[p.ID] {
			return fmt.Errorf("product %q: ID and Name are required, each ID once", p.ID)
		}
		seen[p.ID] = true
		if p.Unit != "" && p.Unit != Piece && p.Unit != Page && p.Unit != Area {
			return fmt.Errorf("product %q: unknown Unit %q", p.ID, p.Unit)
		}
		if len(p.Prices) == 0 || p.Prices[0].From > 1 {
			return fmt.Errorf("product %q: the first of Prices must start at 1", p.ID)
		}
		if len(p.Sizes) == 0 || p.Max[0] > maxSide || p.Max[1] > maxSide {
			return fmt.Errorf("product %q: needs one of Sizes, and Max up to %d mm", p.ID, maxSide)
		}
		money := []int64{p.Setup, p.Minimum}
		for i, s := range p.Prices {
			if i > 0 && s.From <= p.Prices[i-1].From {
				return fmt.Errorf("product %q: Prices must go up in From", p.ID)
			}
			money = append(money, s.Each)
		}
		for _, s := range p.Sizes {
			if s.W < 1 || s.H < 1 || s.W > maxSide || s.H > maxSide {
				return fmt.Errorf("product %q: wrong size %q", p.ID, s.Name)
			}
			money = append(money, s.Each)
		}
		for _, o := range p.Options {
			if o.ID == "" || len(o.Choices) == 0 {
				return fmt.Errorf("product %q: an option needs an ID and Choices", p.ID)
			}
			for _, c := range o.Choices {
				if c.ID == "" || strings.ContainsAny(o.ID+c.ID, " =") {
					return fmt.Errorf("product %q: option %q needs IDs without spaces and =", p.ID, o.ID)
				}
				money = append(money, c.Each, c.Once)
			}
		}
		for _, n := range money {
			if n < 0 || n > maxPrice {
				return fmt.Errorf("product %q: prices must be 0 to %d", p.ID, maxPrice)
			}
		}
	}
	return nil
}

// product [Private]: finds a product.
func (m *Module) product(id string) (Product, bool) {
	for _, p := range m.config.Products {
		if p.ID == id {
			return p, true
		}
	}
	return Product{}, false
}

// Price [Public]: returns the price of a job, or what is wrong with it.
func (m *Module) Price(job Job) (Price, error) {
	p, ok := m.product(job.Product)
	if !ok {
		return Price{}, bad("choose a product")
	}
	if job.Quantity < 1 || job.Quantity > maxQuantity {
		return Price{}, bad("quantity: 1 to %d", maxQuantity)
	}
	if job.Rush && m.config.RushPercent < 0 {
		return Price{}, bad("urgent orders are not possible")
	}
	each, once := int64(0), p.Setup
	for _, s := range p.Prices {
		if job.Quantity >= s.From {
			each = s.Each
		}
	}

	size := fmt.Sprintf("%d x %d mm", job.W, job.H)
	known := false
	for _, s := range p.Sizes {
		if s.W == job.W && s.H == job.H {
			each += s.Each
			if s.Name != "" {
				size = s.Name + " (" + size + ")"
			}
			known = true
			break
		}
	}
	if !known && (job.W < 10 || job.H < 10 || max(job.W, job.H) > max(p.Max[0], p.Max[1]) || min(job.W, job.H) > min(p.Max[0], p.Max[1])) {
		if p.Max[0] == 0 {
			return Price{}, bad("choose a size from the list")
		}
		return Price{}, bad("size: 10 mm to %d x %d mm", p.Max[0], p.Max[1])
	}

	words := []string{p.Name, size, fmt.Sprintf("%d pieces", job.Quantity)}
	if job.Quantity == 1 {
		words[2] = "1 piece"
	}
	units := job.Quantity
	switch p.Unit {
	case Page:
		if job.Pages < 1 || job.Pages > maxPages {
			return Price{}, bad("pages: 1 to %d", maxPages)
		}
		units *= job.Pages
		words = append(words, fmt.Sprintf("%d pages", job.Pages))
	case Area:
		units *= (job.W*job.H + 99) / 100 // cm2, divided below
	}

	chosen := map[string]string{}
	for _, pair := range strings.Fields(job.Choices) {
		option, choice, _ := strings.Cut(pair, "=")
		chosen[option] = choice
	}
	for _, o := range p.Options {
		found := false
		for _, c := range o.Choices {
			if c.ID == chosen[o.ID] {
				each, once, found = each+c.Each, once+c.Once, true
				words = append(words, o.Name+": "+c.Name)
			}
		}
		if !found {
			return Price{}, bad("choose: %s", o.Name)
		}
		delete(chosen, o.ID)
	}
	if len(chosen) > 0 {
		return Price{}, bad("unknown choice")
	}

	total := units * each
	if p.Unit == Area {
		total = (total + 9_999) / 10_000
	}
	price := Price{Total: max(total+once, p.Minimum)}
	days := max(p.Days, 1)
	if job.Rush {
		price.Rush = (price.Total*m.config.RushPercent + 99) / 100
		price.Total += price.Rush
		days = min(days, m.config.RushDays)
		words = append(words, "urgent")
	}
	price.Due = time.Now().In(m.config.TimeZone).AddDate(0, 0, days).Format(time.DateOnly)
	price.Summary = strings.Join(words, ", ")
	return price, nil
}

// DefaultProducts [Public]: examples to change, with example prices in US cents.
func DefaultProducts() []Product {
	sides := Option{ID: "sides", Name: "Sides", Choices: []Choice{{ID: "1", Name: "One side"}, {ID: "2", Name: "Both sides", Each: 3}}}
	return []Product{
		{ID: "cards", Name: "Business cards", Sizes: []Size{{Name: "Card", W: 90, H: 54}, {Name: "Square", W: 60, H: 60}}, Prices: []Step{{1, 8}, {200, 6}, {500, 5}, {1000, 4}}, Setup: 200, Bleed: 3, DPI: 300, Days: 3, Amounts: []int64{100, 200, 500, 1000},
			Options: []Option{sides, {ID: "paper", Name: "Paper", Choices: []Choice{{ID: "matt", Name: "Matt"}, {ID: "gloss", Name: "Glossy"}, {ID: "thick", Name: "Extra thick", Each: 4}}}, {ID: "corners", Name: "Corners", Choices: []Choice{{ID: "square", Name: "Square"}, {ID: "round", Name: "Round", Once: 300}}}}},
		{ID: "invitations", Name: "Invitation cards", Sizes: []Size{{Name: "5 x 7 in", W: 127, H: 178}, {Name: "A5", W: 148, H: 210}}, Prices: []Step{{1, 60}, {100, 45}, {300, 35}}, Setup: 500, Bleed: 3, DPI: 300, Days: 5, Amounts: []int64{50, 100, 200, 300, 500},
			Options: []Option{sides, {ID: "paper", Name: "Paper", Choices: []Choice{{ID: "matt", Name: "Matt"}, {ID: "pearl", Name: "Pearl", Each: 15}}}, {ID: "envelope", Name: "Envelope", Choices: []Choice{{ID: "none", Name: "None"}, {ID: "white", Name: "White", Each: 10}, {ID: "gold", Name: "Gold foil", Each: 35}}}}},
		{ID: "flyers", Name: "Flyers", Sizes: []Size{{Name: "A5", W: 148, H: 210}, {Name: "A4", W: 210, H: 297, Each: 8}}, Prices: []Step{{1, 15}, {250, 9}, {1000, 6}}, Setup: 300, Bleed: 3, DPI: 300, Days: 3, Amounts: []int64{100, 250, 500, 1000},
			Options: []Option{sides, {ID: "fold", Name: "Fold", Choices: []Choice{{ID: "none", Name: "Flat"}, {ID: "half", Name: "In half", Each: 2}, {ID: "three", Name: "In three", Each: 3}}}}},
		{ID: "documents", Name: "Documents and books", Unit: Page, Sizes: []Size{{Name: "A4", W: 210, H: 297}, {Name: "A5", W: 148, H: 210}}, Prices: []Step{{1, 3}, {50, 2}}, Minimum: 50, DPI: 200, Days: 1, Amounts: []int64{1, 2, 5, 10},
			Options: []Option{{ID: "color", Name: "Color", Choices: []Choice{{ID: "black", Name: "Black"}, {ID: "color", Name: "Color", Each: 12}}}, {ID: "binding", Name: "Binding", Choices: []Choice{{ID: "none", Name: "Loose"}, {ID: "staple", Name: "Stapled", Once: 50}, {ID: "spiral", Name: "Spiral", Once: 200}}}}},
		{ID: "banners", Name: "Banners", Unit: Area, Sizes: []Size{{W: 2000, H: 1000}, {W: 3000, H: 1000}}, Max: [2]int64{10_000, 3_000}, Prices: []Step{{1, 500}, {10, 400}}, Minimum: 500, DPI: 72, Days: 2, Amounts: []int64{1, 2, 5, 10},
			Options: []Option{{ID: "edge", Name: "Edge", Choices: []Choice{{ID: "rings", Name: "Metal rings"}, {ID: "cut", Name: "Only cut"}, {ID: "pole", Name: "Pocket for a pole", Each: 100}}}}},
		{ID: "stickers", Name: "Stickers", Unit: Area, Sizes: []Size{{W: 50, H: 50}, {W: 100, H: 50}}, Max: [2]int64{1_000, 1_000}, Prices: []Step{{1, 1500}, {500, 1200}}, Setup: 200, Minimum: 500, Bleed: 2, DPI: 300, Days: 3, Amounts: []int64{100, 200, 500, 1000},
			Options: []Option{{ID: "material", Name: "Material", Choices: []Choice{{ID: "paper", Name: "Paper"}, {ID: "vinyl", Name: "Waterproof", Each: 600}}}}},
	}
}

var errFile = errors.New("this file cannot be read")
