// Package printapi:
//
//	prints := printapi.New(printapi.Config{Router: r, DB: db.DB, Dialect: string(db.Dialect), Admin: perms.Require("print", "manage")})
//	err := prints.Init()
//
// Routes: GET /api/print/products  POST /api/print/price  POST /api/print/orders  /api/print/admin
// Custom: Config{Products: myProducts, UI: printui.New(printui.Config{}), Store: fileapi.S3FromEnv()}
package printapi

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	dbtable "github.com/SORNISITH/db-table"
	fileapi "github.com/SORNISITH/file-api"
	guardapi "github.com/SORNISITH/guard-api"
	"github.com/gin-gonic/gin"
)

// Steps of an order.
const (
	Checking  = "new"      // the shop checks the file
	Proof     = "proof"    // the customer looks at the preview
	Approved  = "approved" // the customer said yes
	Printing  = "printing"
	Finishing = "finishing" // cut, fold, laminate
	Ready     = "ready"
	Done      = "done" // picked up or delivered
	Cancelled = "cancelled"
)

// Steps [Public]: returns all steps in their order.
func Steps() []string {
	return []string{Checking, Proof, Approved, Printing, Finishing, Ready, Done, Cancelled}
}

// Order [Public]: one print job.
type Order struct {
	Code      string `json:"code" db:"code,key,size=20"` // for the customer, "K7QF-29XM"
	Job              // what to print
	Summary   string `json:"summary" db:"summary,size=1000"` // "Business cards, 90 x 54 mm, 200 pieces, Matt paper"
	Name      string `json:"name" db:"name,size=100"`
	Phone     string `json:"phone" db:"phone,size=30,index"`
	PhoneKey  string `json:"-" db:"phone_key,size=30,index"` // only the digits, for the search
	Address   string `json:"address" db:"address,size=500"`  // "" = the customer comes to the shop
	Note      string `json:"note" db:"note,size=2000"`       // from the customer
	Status    string `json:"status" db:"status,size=20,index"`
	Price     int64  `json:"price" db:"price"` // cents
	Paid      int64  `json:"paid" db:"paid"`   // cents the shop has received
	Due       string `json:"due" db:"due,size=10,index"`
	FileID    string `json:"-" db:"file_id,size=40"`
	FileName  string `json:"file_name" db:"file_name,size=200"`
	FileType  string `json:"file_type" db:"file_type,size=40"`
	Checks    string `json:"checks" db:"checks,size=1000"` // problems of the file, one per line
	ProofID   string `json:"proof" db:"proof_id,size=40"`  // changes with each new preview
	ProofType string `json:"proof_type" db:"proof_type,size=40"`
	Agreed    bool   `json:"agreed" db:"agreed"`                           // the customer said yes to preview and price
	Answer    string `json:"answer" db:"answer,size=1000"`                 // what the customer wants to change
	Message   string `json:"message" db:"message,size=1000"`               // for the customer
	ShopNote  string `json:"shop_note,omitempty" db:"shop_note,size=2000"` // only for the shop
	CreatedAt int64  `json:"created_at" db:"created_at,index"`
	UpdatedAt int64  `json:"updated_at" db:"updated_at,index"`
	Links     []Link `json:"links,omitempty"` // from Config.Links, only for the customer
}

// Link [Public]: a button for the customer, "Pay $12.50" or "News on Telegram".
type Link struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

// Frontend [Interface]: mounts the pages.
type Frontend interface {
	Mount(router gin.IRouter, api string) error
}

// Config [Public]: settings and dependencies.
type Config struct {
	Router      gin.IRouter                                   // r, or nil -> no routes
	DB          *sql.DB                                       // required
	Dialect     string                                        // "sqlite" (default) | "postgres" | "mysql"
	Table       string                                        // "nz_print_orders" (default)
	Prefix      string                                        // "/api/print" (default)
	Products    []Product                                     // printapi.DefaultProducts() (default), example prices
	Currency    string                                        // "USD" (default), prices in cents; "KHR" in riel
	RushPercent int64                                         // 50 (default) is added for an urgent order, -1 -> no urgent orders
	RushDays    int                                           // 1 (default)
	Store       fileapi.Store                                 // fileapi.Disk{Dir: "./uploads/print"} (default) | fileapi.S3FromEnv()
	MaxSize     int64                                         // 50 << 20 (default), bytes of one file
	Pages       PageReader                                    // printapi.Poppler (default), reads the page sizes of a PDF
	TimeZone    *time.Location                                // time.Local (default), for the day it is ready
	Check       func(order *Order) error                      // own rules, the error is shown to the customer
	OnChange    func(ctx context.Context, order Order)        // tell the customer: SMS, Telegram; runs after a new order, step, price or answer
	Links       func(ctx context.Context, order Order) []Link // buttons on the page of the customer: pay, Telegram
	Limit       gin.HandlerFunc                               // guardapi.Limit(20, 20) (default), for each visitor
	UploadLimit gin.HandlerFunc                               // guardapi.Limit(2, 6) (default), orders and files of each visitor
	Admin       gin.HandlerFunc                               // perms.Require("print", "manage"); nil -> no admin routes
	UI          Frontend                                      // printui.New(printui.Config{}), or nil -> no pages
	Logger      *slog.Logger                                  // slog.Default() (default)
}

// Module [Public]: takes print orders.
type Module struct {
	config Config
	orders dbtable.Table[Order]
}

// Error [Public]: a message for the user with its HTTP status.
type Error struct {
	Status  int
	Message string
}

// Error [Public]: returns the message.
func (e *Error) Error() string { return e.Message }

var (
	ErrNotFound error = &Error{http.StatusNotFound, "not found, check the code and the phone number"}
	ErrChanged  error = &Error{http.StatusConflict, "the order has changed, look again"}
)

// bad [Private]: an error for wrong input.
func bad(format string, args ...any) error {
	return &Error{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

// New [Public]: creates the module.
func New(config Config) *Module {
	if config.Dialect == "" {
		config.Dialect = "sqlite"
	}
	if config.Table == "" {
		config.Table = "nz_print_orders"
	}
	if config.Prefix == "" {
		config.Prefix = "/api/print"
	}
	if len(config.Products) == 0 {
		config.Products = DefaultProducts()
	}
	if config.Currency == "" {
		config.Currency = "USD"
	}
	if config.RushPercent == 0 {
		config.RushPercent = 50
	}
	if config.RushDays == 0 {
		config.RushDays = 1
	}
	if config.Store == nil {
		config.Store = fileapi.Disk{Dir: "./uploads/print"}
	}
	if config.MaxSize <= 0 {
		config.MaxSize = 50 << 20
	}
	if config.Pages == nil {
		config.Pages = Poppler
	}
	if config.TimeZone == nil {
		config.TimeZone = time.Local
	}
	if config.Limit == nil {
		config.Limit = guardapi.Limit(20, 20)
	}
	if config.UploadLimit == nil {
		config.UploadLimit = guardapi.Limit(2, 6)
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	return &Module{config: config, orders: dbtable.Table[Order]{DB: config.DB, Dialect: config.Dialect, Name: config.Table}}
}

// Init [Public]: checks the products, creates the table and mounts the routes.
func (m *Module) Init() error {
	c := m.config
	if c.DB == nil {
		return errors.New("print-api: DB is required")
	}
	if err := checkProducts(c.Products); err != nil {
		return fmt.Errorf("print-api: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.orders.Sync(ctx); err != nil {
		return fmt.Errorf("print-api: %w", err)
	}
	if c.Router == nil {
		return nil
	}
	m.mount(c.Router.Group(c.Prefix))
	if c.UI != nil {
		return c.UI.Mount(c.Router, c.Prefix)
	}
	return nil
}

// newCode [Private]: returns a code that is easy to read, "K7QF-29XM".
func newCode() string {
	const letters = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32, without I O 0 1
	random := make([]byte, 8)
	_, _ = rand.Read(random)
	for i := range random {
		random[i] = letters[random[i]%32]
	}
	return string(random[:4]) + "-" + string(random[4:])
}

// digits [Private]: keeps the numbers of a phone without the country, "+855 12 345" and "012 345" are the same.
func digits(phone string) string {
	only := strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, phone)
	if strings.HasPrefix(strings.TrimSpace(phone), "+855") || strings.HasPrefix(only, "00855") {
		only = strings.TrimPrefix(strings.TrimPrefix(only, "00"), "855")
	}
	return strings.TrimLeft(only, "0")
}

// clean [Private]: removes spaces around the text and letters that databases refuse, and checks its length.
func clean(name string, text *string, size int, required bool) error {
	*text = strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(*text, ""), "\x00", ""))
	if required && *text == "" {
		return bad("%s is required", name)
	}
	if len([]rune(*text)) > size {
		return bad("%s: %d characters at most", name, size)
	}
	return nil
}

// checkTexts [Private]: cleans and checks the texts of an order.
func checkTexts(o *Order) error {
	if err := errors.Join(clean("name", &o.Name, 100, true), clean("phone", &o.Phone, 30, true), clean("address", &o.Address, 500, false), clean("note", &o.Note, 2000, false),
		clean("message", &o.Message, 1000, false), clean("shop_note", &o.ShopNote, 2000, false), clean("answer", &o.Answer, 1000, false)); err != nil {
		return err
	}
	if o.PhoneKey = digits(o.Phone); len(o.PhoneKey) < 5 {
		return bad("wrong phone")
	}
	return nil
}

// Open [Public]: saves a new order; seen is the price the customer saw, file can be nil.
func (m *Module) Open(ctx context.Context, o Order, seen int64, file io.Reader, fileName string) (Order, error) {
	price, err := m.Price(o.Job)
	if err != nil {
		return o, err
	}
	if seen != price.Total {
		return o, &Error{http.StatusConflict, "the price has changed, look again"}
	}
	o = Order{Job: o.Job, Name: o.Name, Phone: o.Phone, Address: o.Address, Note: o.Note}
	if err := checkTexts(&o); err != nil {
		return o, err
	}
	o.Code, o.Status, o.Price, o.Due, o.Summary = newCode(), Checking, price.Total, price.Due, price.Summary
	o.CreatedAt = time.Now().UnixMilli()
	o.UpdatedAt = o.CreatedAt
	if m.config.Check != nil {
		if err := m.config.Check(&o); err != nil {
			return o, bad("%s", err)
		}
	}
	if file != nil {
		if err := m.saveFile(ctx, &o, file, fileName); err != nil {
			return o, err
		}
	}
	if err := m.orders.Insert(ctx, o); err != nil {
		m.dropFile(ctx, o.FileID)
		return o, err
	}
	m.changed(ctx, o)
	return o, nil
}

// Order [Public]: returns an order.
func (m *Module) Order(ctx context.Context, code string) (Order, error) {
	found, err := m.orders.Find(ctx, "WHERE code = ?", strings.ToUpper(strings.TrimSpace(code)))
	if err == nil && len(found) == 0 {
		err = ErrNotFound
	}
	if err != nil {
		return Order{}, err
	}
	return found[0], nil
}

// Orders [Public]: returns 50 orders, the most urgent first; status "" = all open ones, search finds a code or a phone number.
func (m *Module) Orders(ctx context.Context, status, search string, page int) ([]Order, error) {
	offset := (min(max(page, 1), 1_000_000) - 1) * 50
	if search = strings.TrimSpace(search); search != "" {
		return m.orders.Find(ctx, "WHERE code = ? OR phone_key = ? ORDER BY created_at DESC, code LIMIT 50 OFFSET ?", strings.ToUpper(search), digits(search), offset)
	}
	if status != "" {
		return m.orders.Find(ctx, "WHERE status = ? ORDER BY updated_at DESC, code LIMIT 50 OFFSET ?", status, offset)
	}
	return m.orders.Find(ctx, "WHERE status <> ? AND status <> ? ORDER BY due, created_at, code LIMIT 50 OFFSET ?", Done, Cancelled, offset)
}

// Track [Public]: returns an order for the customer who knows the code and the phone number.
func (m *Module) Track(ctx context.Context, code, phone string) (Order, error) {
	o, err := m.Order(ctx, code)
	if err == nil && o.PhoneKey != digits(phone) {
		err = ErrNotFound
	}
	if err != nil {
		return Order{}, err
	}
	return o, nil
}

// Change [Public]: changes an order; a new price or preview needs a new yes, and nothing is printed without it.
func (m *Module) Change(ctx context.Context, code string, change func(o *Order) error) (Order, error) {
	old, err := m.Order(ctx, code)
	if err != nil {
		return old, err
	}
	o := old
	if err := change(&o); err != nil {
		return old, err
	}
	if err := checkTexts(&o); err != nil {
		return old, err
	}
	at, before := slices.Index(Steps(), o.Status), slices.Index(Steps(), old.Status)
	printing := slices.Index(Steps(), Printing)
	switch {
	case at < 0:
		return old, bad("unknown status, use: %s", strings.Join(Steps(), ", "))
	case o.Price < 0 || o.Paid < 0:
		return old, bad("the price cannot be below 0")
	}
	if _, err := time.Parse(time.DateOnly, o.Due); err != nil {
		return old, bad("due: use a day like 2026-12-31")
	}
	if (o.Price != old.Price || o.ProofID != old.ProofID) && before < printing {
		o.Agreed = false
		if o.Status == Approved {
			o.Status = Proof
		}
	}
	if o.Agreed && !old.Agreed && at < printing {
		o.Status, o.Answer = Approved, ""
	}
	if !o.Agreed && slices.Contains([]string{Approved, Printing, Finishing, Ready, Done}, o.Status) {
		return old, &Error{http.StatusConflict, "the customer has not said yes yet"}
	}
	o.UpdatedAt = max(time.Now().UnixMilli(), old.UpdatedAt+1)
	// updated_at guards the row: two people who change it together do not lose a change.
	n, err := m.orders.Exec(ctx, `UPDATE {t} SET name = ?, phone = ?, phone_key = ?, address = ?, note = ?, status = ?, price = ?, paid = ?, due = ?, file_id = ?, file_name = ?, file_type = ?, checks = ?,
		proof_id = ?, proof_type = ?, agreed = ?, answer = ?, message = ?, shop_note = ?, updated_at = ? WHERE code = ? AND updated_at = ?`,
		o.Name, o.Phone, o.PhoneKey, o.Address, o.Note, o.Status, o.Price, o.Paid, o.Due, o.FileID, o.FileName, o.FileType, o.Checks,
		o.ProofID, o.ProofType, o.Agreed, o.Answer, o.Message, o.ShopNote, o.UpdatedAt, old.Code, old.UpdatedAt)
	if err != nil {
		return old, err
	}
	if n == 0 {
		return old, &Error{http.StatusConflict, "someone else changed it, load it again"}
	}
	for _, id := range []string{old.FileID, old.ProofID} {
		if id != o.FileID && id != o.ProofID {
			m.dropFile(ctx, id)
		}
	}
	if o.Status != old.Status || o.Price != old.Price || o.Message != old.Message || o.Answer != old.Answer || o.ProofID != old.ProofID || o.FileID != old.FileID {
		m.changed(ctx, o)
	}
	return o, nil
}

// SetFile [Public]: saves a better file of the customer, until they have said yes.
func (m *Module) SetFile(ctx context.Context, code string, file io.Reader, name string) (Order, error) {
	return m.withFile(ctx, code, func(o *Order) error {
		if o.Status != Checking && o.Status != Proof {
			return &Error{http.StatusConflict, "the file cannot be changed any more, call the shop"}
		}
		o.Status, o.ProofID, o.ProofType, o.Agreed = Checking, "", "", false
		return m.saveFile(ctx, o, file, name)
	}, func(o Order) string { return o.FileID })
}

// SetProof [Public]: saves the preview of the shop and asks the customer.
func (m *Module) SetProof(ctx context.Context, code string, file io.Reader) (Order, error) {
	return m.withFile(ctx, code, func(o *Order) error {
		if !slices.Contains([]string{Checking, Proof, Approved}, o.Status) {
			return &Error{http.StatusConflict, "a preview is only possible before printing"}
		}
		id, kind, _, err := m.store(ctx, *o, file)
		if err == nil {
			o.ProofID, o.ProofType, o.Status, o.Answer = id, kind, Proof, ""
		}
		return err
	}, func(o Order) string { return o.ProofID })
}

// withFile [Private]: changes an order with a new file, and deletes the file when the order is not saved.
func (m *Module) withFile(ctx context.Context, code string, change func(o *Order) error, file func(o Order) string) (Order, error) {
	saved := ""
	o, err := m.Change(ctx, code, func(o *Order) error {
		before := file(*o)
		err := change(o)
		if id := file(*o); id != before {
			saved = id
		}
		return err
	})
	if err != nil {
		m.dropFile(ctx, saved)
	}
	return o, err
}

// Reply [Public]: saves yes, or what to change, for the preview and price the customer saw.
func (m *Module) Reply(ctx context.Context, code, proof string, price int64, yes bool, text string) (Order, error) {
	return m.Change(ctx, code, func(o *Order) error {
		if o.Status != Proof || o.ProofID != proof || o.Price != price {
			return ErrChanged
		}
		if yes {
			o.Agreed = true
			return nil
		}
		if err := clean("what to change", &text, 1000, true); err != nil {
			return err
		}
		o.Status, o.Answer = Checking, text
		return nil
	})
}

// Files [Public]: returns the IDs of all files in the Store, for a backup.
func (m *Module) Files(ctx context.Context) ([]string, error) {
	orders, err := m.orders.Find(ctx, "WHERE file_id <> '' OR proof_id <> ''")
	var ids []string
	for _, o := range orders {
		for _, id := range []string{o.FileID, o.ProofID} {
			if id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids, err
}

// Clean [Public]: deletes the files of finished orders after this time, they can be private.
func (m *Module) Clean(ctx context.Context, age time.Duration) (int, error) {
	old, err := m.orders.Find(ctx, "WHERE (status = ? OR status = ?) AND updated_at < ? AND (file_id <> '' OR proof_id <> '')", Done, Cancelled, time.Now().Add(-age).UnixMilli())
	for i, o := range old {
		for _, id := range []string{o.FileID, o.ProofID} {
			if id != "" {
				err = errors.Join(err, m.config.Store.Delete(ctx, id))
			}
		}
		if err == nil {
			_, err = m.orders.Exec(ctx, "UPDATE {t} SET file_id = '', proof_id = '' WHERE code = ?", o.Code)
		}
		if err != nil {
			return i, err
		}
	}
	return len(old), err
}

// changed [Private]: tells the app about a change.
func (m *Module) changed(ctx context.Context, o Order) {
	if m.config.OnChange != nil {
		m.config.OnChange(context.WithoutCancel(ctx), o)
	}
}
