package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/smtp"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joho/godotenv"
	_ "modernc.org/sqlite"
)

// ===========================================================================
// CONFIGURATION
// ===========================================================================

// Config holds all application configuration loaded from environment variables.
type Config struct {
	// Server
	Port            string
	BaseURL         string
	Environment     string // "development" or "production"
	SecretKey       string // Used for signing cookies and tokens
	CSRFSecret      string // Separate secret for CSRF tokens
	SessionDuration time.Duration

	// Database
	DBPath string

	// Stripe
	StripeSecretKey      string
	StripePublishableKey string
	StripeWebhookSecret  string

	// USPS Address API v3
	USPSClientID     string
	USPSClientSecret string

	// SMTP Email
	SMTPHost     string
	SMTPPort     string
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string
	SMTPEnabled  bool

	// Business
	StoreName       string
	TaxRate         float64 // e.g. 0.07 for 7%
	ShippingCents   int64   // flat rate shipping
	FreeShipMinimum int64   // free shipping threshold in cents

	// File paths
	StaticDir  string
	UploadDir  string
	DataDir    string
}

// LoadConfig reads configuration from environment variables with sensible defaults.
func LoadConfig() *Config {
	cfg := &Config{
		Port:            getEnv("PORT", ":8080"),
		BaseURL:         getEnv("BASE_URL", "http://localhost:8080"),
		Environment:     getEnv("ENVIRONMENT", "development"),
		SecretKey:       getEnv("SECRET_KEY", "change-me-in-production-"+generateRandomString(16)),
		CSRFSecret:      getEnv("CSRF_SECRET", "csrf-change-me-"+generateRandomString(16)),
		SessionDuration: parseDuration(getEnv("SESSION_DURATION", "720h")), // 30 days

		DBPath: getEnv("DB_PATH", "./data/nativeseedco.db"),

		StripeSecretKey:      getEnv("STRIPE_SECRET_KEY", ""),
		StripePublishableKey: getEnv("STRIPE_PUBLISHABLE_KEY", ""),
		StripeWebhookSecret:  getEnv("STRIPE_WEBHOOK_SECRET", ""),

		USPSClientID:     getEnv("USPS_CLIENT_ID", ""),
		USPSClientSecret: getEnv("USPS_CLIENT_SECRET", ""),

		SMTPHost:     getEnv("SMTP_HOST", ""),
		SMTPPort:     getEnv("SMTP_PORT", "587"),
		SMTPUsername: getEnv("SMTP_USERNAME", ""),
		SMTPPassword: getEnv("SMTP_PASSWORD", ""),
		SMTPFrom:     getEnv("SMTP_FROM", "noreply@nativeseedco.local"),

		StoreName:       getEnv("STORE_NAME", "Missouri Native Seedling Co."),
		TaxRate:         parseFloat(getEnv("TAX_RATE", "0.07")),
		ShippingCents:   parseInt64(getEnv("SHIPPING_CENTS", "799")),
		FreeShipMinimum: parseInt64(getEnv("FREE_SHIP_MINIMUM_CENTS", "5000")),

		StaticDir: getEnv("STATIC_DIR", "./static"),
		UploadDir: getEnv("UPLOAD_DIR", "./uploads"),
		DataDir:   getEnv("DATA_DIR", "./data"),
	}

	cfg.SMTPEnabled = cfg.SMTPHost != "" && cfg.SMTPUsername != ""

	return cfg
}

func getEnv(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok && val != "" {
		return val
	}
	return fallback
}

func parseDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 720 * time.Hour
	}
	return d
}

func parseFloat(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0.0
	}
	return f
}

func parseInt64(s string) int64 {
	i, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return i
}

// ===========================================================================
// MODELS
// ===========================================================================

// User represents a registered customer or admin.
type User struct {
	ID            int64
	Email         string
	PasswordHash  string
	Salt          string
	Name          string
	Role          string // "customer" or "admin"
	EmailVerified bool
	CreatedAt     time.Time

	ShippingAddress string
	ShippingCity    string
	ShippingState   string
	ShippingZip     string
}

// EmailVerificationToken for confirming email addresses.
type EmailVerificationToken struct {
	ID        int64
	UserID    int64
	Token     string
	ExpiresAt time.Time
	Used      bool
}

// Session represents an authenticated user session.
type Session struct {
	ID        int64
	UserID    int64
	Token     string
	ExpiresAt time.Time
}

// Product represents a plant available for purchase.
type Product struct {
	ID          int64
	Name        string
	Slug        string
	Description string
	PriceCents  int64
	Stock       int
	ImagePath   string
	IsNative    bool
	Sunlight    string // "full", "partial", "shade"
	WaterNeeds  string // "low", "moderate", "high"
	BloomSeason string // "spring", "summer", "fall", etc.
	Height      string // e.g. "24-36 inches"
	CareNotes   string
	Active      bool
	CreatedAt   time.Time
}

// PriceFormatted returns the price as a formatted dollar string.
func (p *Product) PriceFormatted() string {
	return fmt.Sprintf("$%.2f", float64(p.PriceCents)/100.0)
}

// Cart represents a shopping cart, either for a logged-in user or anonymous session.
type Cart struct {
	ID           int64
	UserID       sql.NullInt64
	SessionToken string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	Items        []CartItem
}

// TotalCents returns the total price of all items in the cart.
func (c *Cart) TotalCents() int64 {
	var total int64
	for _, item := range c.Items {
		total += item.PriceCents * int64(item.Quantity)
	}
	return total
}

// TotalFormatted returns the cart total as a formatted dollar string.
func (c *Cart) TotalFormatted() string {
	return fmt.Sprintf("$%.2f", float64(c.TotalCents())/100.0)
}

// ItemCount returns the total number of items in the cart.
func (c *Cart) ItemCount() int {
	count := 0
	for _, item := range c.Items {
		count += item.Quantity
	}
	return count
}

// CartItem represents a single product in a cart.
type CartItem struct {
	ID         int64
	CartID     int64
	ProductID  int64
	Quantity   int
	// Joined fields
	ProductName string
	PriceCents  int64
	ImagePath   string
	Slug        string
	Stock       int
}

// Order represents a completed or in-progress order.
type Order struct {
	ID               int64
	UserID           sql.NullInt64
	Email            string
	OrderNumber      string
	Status           string // "pending", "paid", "processing", "shipped", "delivered", "cancelled", "refunded"
	SubtotalCents    int64
	ShippingCents    int64
	TaxCents         int64
	TotalCents       int64
	ShippingName     string
	ShippingAddress  string
	ShippingCity     string
	ShippingState    string
	ShippingZip      string
	StripeSessionID  string
	StripePaymentID  string
	GuestToken       string
	Notes            string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	Items            []OrderItem
	StatusEvents     []OrderStatusEvent
}

// TotalFormatted returns the order total as a formatted dollar string.
func (o *Order) TotalFormatted() string {
	return fmt.Sprintf("$%.2f", float64(o.TotalCents)/100.0)
}

// SubtotalFormatted returns the subtotal as a formatted dollar string.
func (o *Order) SubtotalFormatted() string {
	return fmt.Sprintf("$%.2f", float64(o.SubtotalCents)/100.0)
}

// OrderItem represents a product line in an order.
type OrderItem struct {
	ID          int64
	OrderID     int64
	ProductID   int64
	ProductName string
	PriceCents  int64
	Quantity    int
}

// LineTotal returns the total for this line item.
func (oi *OrderItem) LineTotal() int64 {
	return oi.PriceCents * int64(oi.Quantity)
}

// OrderStatusEvent records status changes on an order.
type OrderStatusEvent struct {
	ID        int64
	OrderID   int64
	Status    string
	Note      string
	CreatedAt time.Time
}

// Payment records Stripe payment information.
type Payment struct {
	ID              int64
	OrderID         int64
	StripeSessionID string
	StripePaymentID string
	AmountCents     int64
	Status          string // "pending", "succeeded", "failed", "refunded"
	CreatedAt       time.Time
}

// InventoryEvent tracks stock changes for auditing.
type InventoryEvent struct {
	ID        int64
	ProductID int64
	Delta     int
	Reason    string // "sale", "restock", "adjustment", "cancellation"
	OrderID   sql.NullInt64
	CreatedAt time.Time
}

// SiteContentBlock for editable content managed by admins.
type SiteContentBlock struct {
	ID        int64
	Key       string
	Title     string
	Body      string
	UpdatedAt time.Time
}

// GuestOrderAccessToken allows guests to view their order without an account.
type GuestOrderAccessToken struct {
	ID        int64
	OrderID   int64
	Token     string
	Email     string
	ExpiresAt time.Time
}

// ===========================================================================
// APPLICATION STATE
// ===========================================================================

// App holds the application dependencies and state.
type App struct {
	Config *Config
	DB     *sql.DB
	mu     sync.RWMutex
}

// ===========================================================================
// DATABASE SCHEMA
// ===========================================================================

const schemaSQL = `
CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    email TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    salt TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL DEFAULT 'customer',
    email_verified INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    shipping_address TEXT NOT NULL DEFAULT '',
    shipping_city TEXT NOT NULL DEFAULT '',
    shipping_state TEXT NOT NULL DEFAULT '',
    shipping_zip TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS email_verification_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL,
    token TEXT NOT NULL UNIQUE,
    expires_at DATETIME NOT NULL,
    used INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE IF NOT EXISTS sessions (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL,
    token TEXT NOT NULL UNIQUE,
    expires_at DATETIME NOT NULL,
    FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE IF NOT EXISTS products (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL,
    slug TEXT NOT NULL UNIQUE,
    description TEXT NOT NULL DEFAULT '',
    price_cents INTEGER NOT NULL,
    stock INTEGER NOT NULL DEFAULT 0,
    image_path TEXT NOT NULL DEFAULT '',
    is_native INTEGER NOT NULL DEFAULT 1,
    sunlight TEXT NOT NULL DEFAULT 'full',
    water_needs TEXT NOT NULL DEFAULT 'moderate',
    bloom_season TEXT NOT NULL DEFAULT '',
    height TEXT NOT NULL DEFAULT '',
    care_notes TEXT NOT NULL DEFAULT '',
    active INTEGER NOT NULL DEFAULT 1,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS carts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER,
    session_token TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE IF NOT EXISTS cart_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    cart_id INTEGER NOT NULL,
    product_id INTEGER NOT NULL,
    quantity INTEGER NOT NULL DEFAULT 1,
    FOREIGN KEY (cart_id) REFERENCES carts(id) ON DELETE CASCADE,
    FOREIGN KEY (product_id) REFERENCES products(id)
);

CREATE TABLE IF NOT EXISTS orders (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER,
    email TEXT NOT NULL DEFAULT '',
    order_number TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL DEFAULT 'pending',
    subtotal_cents INTEGER NOT NULL DEFAULT 0,
    shipping_cents INTEGER NOT NULL DEFAULT 0,
    tax_cents INTEGER NOT NULL DEFAULT 0,
    total_cents INTEGER NOT NULL DEFAULT 0,
    shipping_name TEXT NOT NULL DEFAULT '',
    shipping_address TEXT NOT NULL DEFAULT '',
    shipping_city TEXT NOT NULL DEFAULT '',
    shipping_state TEXT NOT NULL DEFAULT '',
    shipping_zip TEXT NOT NULL DEFAULT '',
    stripe_session_id TEXT NOT NULL DEFAULT '',
    stripe_payment_id TEXT NOT NULL DEFAULT '',
    guest_token TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (user_id) REFERENCES users(id)
);

CREATE TABLE IF NOT EXISTS order_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id INTEGER NOT NULL,
    product_id INTEGER NOT NULL,
    product_name TEXT NOT NULL,
    price_cents INTEGER NOT NULL,
    quantity INTEGER NOT NULL DEFAULT 1,
    FOREIGN KEY (order_id) REFERENCES orders(id),
    FOREIGN KEY (product_id) REFERENCES products(id)
);

CREATE TABLE IF NOT EXISTS order_status_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id INTEGER NOT NULL,
    status TEXT NOT NULL,
    note TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (order_id) REFERENCES orders(id)
);

CREATE TABLE IF NOT EXISTS payments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id INTEGER NOT NULL,
    stripe_session_id TEXT NOT NULL DEFAULT '',
    stripe_payment_id TEXT NOT NULL DEFAULT '',
    amount_cents INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'pending',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (order_id) REFERENCES orders(id)
);

CREATE TABLE IF NOT EXISTS inventory_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    product_id INTEGER NOT NULL,
    delta INTEGER NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    order_id INTEGER,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    FOREIGN KEY (product_id) REFERENCES products(id),
    FOREIGN KEY (order_id) REFERENCES orders(id)
);

CREATE TABLE IF NOT EXISTS site_content_blocks (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    key TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL DEFAULT '',
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS guest_order_access_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id INTEGER NOT NULL,
    token TEXT NOT NULL UNIQUE,
    email TEXT NOT NULL,
    expires_at DATETIME NOT NULL,
    FOREIGN KEY (order_id) REFERENCES orders(id)
);

CREATE INDEX IF NOT EXISTS idx_users_email ON users(email);
CREATE INDEX IF NOT EXISTS idx_sessions_token ON sessions(token);
CREATE INDEX IF NOT EXISTS idx_products_slug ON products(slug);
CREATE INDEX IF NOT EXISTS idx_products_active ON products(active);
CREATE INDEX IF NOT EXISTS idx_carts_user_id ON carts(user_id);
CREATE INDEX IF NOT EXISTS idx_carts_session_token ON carts(session_token);
CREATE INDEX IF NOT EXISTS idx_cart_items_cart_id ON cart_items(cart_id);
CREATE INDEX IF NOT EXISTS idx_orders_user_id ON orders(user_id);
CREATE INDEX IF NOT EXISTS idx_orders_order_number ON orders(order_number);
CREATE INDEX IF NOT EXISTS idx_orders_status ON orders(status);
CREATE INDEX IF NOT EXISTS idx_orders_guest_token ON orders(guest_token);
CREATE INDEX IF NOT EXISTS idx_order_items_order_id ON order_items(order_id);
CREATE INDEX IF NOT EXISTS idx_payments_order_id ON payments(order_id);
CREATE INDEX IF NOT EXISTS idx_inventory_events_product_id ON inventory_events(product_id);
CREATE INDEX IF NOT EXISTS idx_guest_order_access_tokens_token ON guest_order_access_tokens(token);
`

// InitDB opens the SQLite database, enables WAL mode, and runs the schema.
func InitDB(dbPath string) (*sql.DB, error) {
	if dbPath != ":memory:" {
		idx := strings.LastIndex(dbPath, "/")
		if idx < 0 {
			idx = strings.LastIndex(dbPath, "\\")
		}
		if idx > 0 {
			dir := dbPath[:idx]
			if err := os.MkdirAll(dir, 0755); err != nil {
				return nil, fmt.Errorf("creating data directory: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath+"?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on")
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}

	// Set connection pool for SQLite (single writer)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	// Execute schema
	if _, err := db.Exec(schemaSQL); err != nil {
		return nil, fmt.Errorf("executing schema: %w", err)
	}

	// Migrate: add shipping address columns to users if missing
	for _, col := range []string{"shipping_address", "shipping_city", "shipping_state", "shipping_zip"} {
		db.Exec("ALTER TABLE users ADD COLUMN " + col + " TEXT NOT NULL DEFAULT ''")
	}

	// One-time migrations tracked by name
	db.Exec("CREATE TABLE IF NOT EXISTS migrations (name TEXT PRIMARY KEY)")
	runMigration := func(name string, sql string) {
		var exists int
		db.QueryRow("SELECT 1 FROM migrations WHERE name = ?", name).Scan(&exists)
		if exists == 0 {
			db.Exec(sql)
			db.Exec("INSERT INTO migrations (name) VALUES (?)", name)
		}
	}
	runMigration("fix_image_path_dir", "UPDATE products SET image_path = REPLACE(image_path, '/static/images/', '/static/img/') WHERE image_path LIKE '/static/images/%'")
	runMigration("fix_image_path_ext", "UPDATE products SET image_path = REPLACE(image_path, '.jpg', '.svg') WHERE image_path LIKE '/static/img/%.jpg' AND slug IN ('purple-coneflower','black-eyed-susan','missouri-primrose','wild-bergamot','butterfly-milkweed','prairie-blazing-star','lavender','daylily')")

	return db, nil
}

// ===========================================================================
// SEED DATA
// ===========================================================================

// SeedData populates the database with initial products, admin user, and content blocks.
// It is idempotent: it checks for existing data before inserting.
func SeedData(db *sql.DB, cfg *Config) error {
	// Check if products already exist
	var productCount int
	err := db.QueryRow("SELECT COUNT(*) FROM products").Scan(&productCount)
	if err != nil {
		return fmt.Errorf("checking product count: %w", err)
	}
	if productCount > 0 {
		log.Println("Seed data: products already exist, skipping product seed")
	} else {
		if err := seedProducts(db); err != nil {
			return fmt.Errorf("seeding products: %w", err)
		}
		log.Println("Seed data: inserted sample products")
	}

	// Check if admin user exists
	var adminCount int
	err = db.QueryRow("SELECT COUNT(*) FROM users WHERE role = 'admin'").Scan(&adminCount)
	if err != nil {
		return fmt.Errorf("checking admin count: %w", err)
	}
	if adminCount == 0 {
		if err := seedAdminUser(db); err != nil {
			return fmt.Errorf("seeding admin user: %w", err)
		}
		log.Println("Seed data: created default admin user (admin@nativeseedco.local / admin123)")
	}

	// Seed content blocks
	if err := seedContentBlocks(db); err != nil {
		return fmt.Errorf("seeding content blocks: %w", err)
	}

	return nil
}

func seedProducts(db *sql.DB) error {
	type productSeed struct {
		Name        string
		Slug        string
		Description string
		PriceCents  int64
		Stock       int
		ImagePath   string
		IsNative    bool
		Sunlight    string
		WaterNeeds  string
		BloomSeason string
		Height      string
		CareNotes   string
	}

	products := []productSeed{
		{
			Name:        "Purple Coneflower",
			Slug:        "purple-coneflower",
			Description: "Echinacea purpurea is a beloved Missouri native wildflower that attracts butterflies and pollinators throughout the summer. Its sturdy stems produce large daisy-like flowers with distinctive raised copper-orange centers and drooping purple-pink petals. Seed heads persist through winter, providing food for goldfinches. Extremely drought-tolerant once established and naturalizes readily in prairies and gardens.",
			PriceCents:  799,
			Stock:       45,
			ImagePath:   "/static/img/purple-coneflower.svg",
			IsNative:    true,
			Sunlight:    "full",
			WaterNeeds:  "low",
			BloomSeason: "summer",
			Height:      "24-48 inches",
			CareNotes:   "Plant in well-drained soil. Tolerates poor soil, heat, and drought. Divide every 3-4 years. Cut back in late winter. Deer resistant. Zones 3-8.",
		},
		{
			Name:        "Black-Eyed Susan",
			Slug:        "black-eyed-susan",
			Description: "Rudbeckia hirta is one of Missouri's most recognizable wildflowers, painting roadsides and prairies golden-yellow from June through September. This cheerful native produces abundant 2-3 inch daisy-like blooms with dark chocolate centers. Self-sows freely, creating stunning natural drifts. Excellent cut flower that lasts over a week in arrangements.",
			PriceCents:  699,
			Stock:       60,
			ImagePath:   "/static/img/black-eyed-susan.svg",
			IsNative:    true,
			Sunlight:    "full",
			WaterNeeds:  "low",
			BloomSeason: "summer",
			Height:      "24-36 inches",
			CareNotes:   "Thrives in average to poor soil. Extremely adaptable and drought-tolerant. Deadhead for extended bloom or leave seed heads for birds. Short-lived perennial that self-sows reliably. Zones 3-7.",
		},
		{
			Name:        "Missouri Primrose",
			Slug:        "missouri-primrose",
			Description: "Oenothera macrocarpa is a stunning ground-hugging native perennial endemic to Missouri's rocky glades and limestone outcrops. Produces enormous 4-5 inch lemon-yellow cup-shaped flowers that open in late afternoon and glow in evening light. Distinctive large winged seed pods add winter interest. Perfect for rock gardens, slopes, and hellstrip plantings.",
			PriceCents:  899,
			Stock:       30,
			ImagePath:   "/static/img/missouri-primrose.svg",
			IsNative:    true,
			Sunlight:    "full",
			WaterNeeds:  "low",
			BloomSeason: "spring-summer",
			Height:      "6-12 inches",
			CareNotes:   "Requires excellent drainage. Thrives in rocky, alkaline soil. Extremely drought-tolerant. Spreads by trailing stems to 24 inches wide. Do not overwater. Zones 4-8.",
		},
		{
			Name:        "Wild Bergamot",
			Slug:        "wild-bergamot",
			Description: "Monarda fistulosa is a fragrant Missouri native mint-family perennial essential to any pollinator garden. Its lavender-pink globular flower clusters bloom for weeks in midsummer, attracting bees, butterflies, and hummingbirds. Aromatic gray-green foliage can be used for herbal tea. Spreads by rhizomes to form attractive colonies in prairie and woodland edge settings.",
			PriceCents:  749,
			Stock:       40,
			ImagePath:   "/static/img/wild-bergamot.svg",
			IsNative:    true,
			Sunlight:    "full",
			WaterNeeds:  "low",
			BloomSeason: "summer",
			Height:      "24-48 inches",
			CareNotes:   "Adaptable to most soils. Good air circulation prevents powdery mildew. Cut back by half in late spring for bushier plants. Divide every 3 years. Deer and rabbit resistant. Zones 3-9.",
		},
		{
			Name:        "Butterfly Milkweed",
			Slug:        "butterfly-milkweed",
			Description: "Asclepias tuberosa is Missouri's showiest native milkweed and a critical host plant for Monarch butterflies. Brilliant orange flower clusters bloom for several weeks in early summer, followed by ornamental seed pods that split to release silky-tailed seeds. Unlike other milkweeds, it has a deep taproot rather than spreading rhizomes, making it well-behaved in garden settings.",
			PriceCents:  999,
			Stock:       25,
			ImagePath:   "/static/img/butterfly-milkweed.svg",
			IsNative:    true,
			Sunlight:    "full",
			WaterNeeds:  "low",
			BloomSeason: "summer",
			Height:      "18-30 inches",
			CareNotes:   "Must have well-drained soil. Slow to establish but long-lived. Do not transplant once established (deep taproot). Late to emerge in spring - mark location. No milky sap like other milkweeds. Zones 3-9.",
		},
		{
			Name:        "Prairie Blazing Star",
			Slug:        "prairie-blazing-star",
			Description: "Liatris pycnostachya is a dramatic Missouri native prairie perennial that sends up striking 3-5 foot spikes of fluffy magenta-purple flowers in mid to late summer. Unlike most spike flowers, it blooms from the top down, creating weeks of color. A magnet for Monarch butterflies during fall migration. Grows from a corm and pairs beautifully with native grasses.",
			PriceCents:  849,
			Stock:       35,
			ImagePath:   "/static/img/prairie-blazing-star.svg",
			IsNative:    true,
			Sunlight:    "full",
			WaterNeeds:  "moderate",
			BloomSeason: "summer-fall",
			Height:      "36-60 inches",
			CareNotes:   "Prefers moist to average well-drained soil. Tolerates clay. May need staking in rich garden soil. Excellent cut flower. Divide corms every 3-4 years. Deer resistant. Zones 3-9.",
		},
		{
			Name:        "Lavender",
			Slug:        "lavender",
			Description: "Lavandula angustifolia is a beloved Mediterranean herb that thrives in Missouri's hot summers when given proper drainage. Fragrant purple flower spikes bloom in early summer above aromatic silvery-gray foliage. Excellent for borders, herb gardens, and containers. Dried flowers retain fragrance for months. Attracts bees and butterflies while repelling deer and rabbits.",
			PriceCents:  1099,
			Stock:       20,
			ImagePath:   "/static/img/lavender.svg",
			IsNative:    false,
			Sunlight:    "full",
			WaterNeeds:  "low",
			BloomSeason: "summer",
			Height:      "12-24 inches",
			CareNotes:   "Requires excellent drainage - amend clay soil with gravel. Do not mulch around crown. Prune after flowering, never into old wood. Protect from winter wet more than cold. 'Munstead' and 'Hidcote' varieties best for Missouri. Zones 5-8.",
		},
		{
			Name:        "Daylily",
			Slug:        "daylily",
			Description: "Hemerocallis 'Stella de Oro' is an incredibly reliable reblooming daylily that flowers from late spring through frost in Missouri gardens. Compact golden-yellow trumpet flowers open fresh each day above neat mounds of grass-like foliage. Virtually indestructible and tolerant of heat, humidity, poor soil, and partial shade. An ideal low-maintenance perennial for any garden.",
			PriceCents:  1299,
			Stock:       50,
			ImagePath:   "/static/img/daylily.svg",
			IsNative:    false,
			Sunlight:    "full",
			WaterNeeds:  "moderate",
			BloomSeason: "spring-fall",
			Height:      "12-18 inches",
			CareNotes:   "Adapts to almost any soil. Remove spent scapes to encourage rebloom. Divide every 3-5 years when clumps become crowded. Minimal pest or disease issues. Tolerates some shade but blooms best in full sun. Zones 3-9.",
		},
	}

	stmt, err := db.Prepare(`
		INSERT INTO products (name, slug, description, price_cents, stock, image_path, is_native, sunlight, water_needs, bloom_season, height, care_notes, active)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, p := range products {
		isNativeInt := 0
		if p.IsNative {
			isNativeInt = 1
		}
		_, err := stmt.Exec(p.Name, p.Slug, p.Description, p.PriceCents, p.Stock, p.ImagePath, isNativeInt, p.Sunlight, p.WaterNeeds, p.BloomSeason, p.Height, p.CareNotes)
		if err != nil {
			return fmt.Errorf("inserting product %s: %w", p.Name, err)
		}
	}

	return nil
}

func seedAdminUser(db *sql.DB) error {
	salt := generateRandomString(32)
	hash := hashPassword("admin123", salt)

	_, err := db.Exec(`
		INSERT INTO users (email, password_hash, salt, name, role, email_verified)
		VALUES (?, ?, ?, ?, 'admin', 1)
	`, "admin@nativeseedco.local", hash, salt, "Admin")
	return err
}

func seedContentBlocks(db *sql.DB) error {
	blocks := []struct {
		Key   string
		Title string
		Body  string
	}{
		{
			Key:   "hero_title",
			Title: "Hero Title",
			Body:  "Grow Missouri Native",
		},
		{
			Key:   "hero_subtitle",
			Title: "Hero Subtitle",
			Body:  "Beautiful native seedlings grown right here in the Show-Me State. Support local ecosystems with plants perfectly adapted to Missouri's climate and soil.",
		},
		{
			Key:   "trust_message",
			Title: "Trust Message",
			Body:  "Family-owned since 2020. Every seedling is grown from locally sourced seed in our Ozark nursery. We guarantee healthy plants arrive ready to thrive in your Missouri garden.",
		},
		{
			Key:   "shipping_policy",
			Title: "Shipping Policy",
			Body:  "We ship live plants Monday through Wednesday to avoid weekend transit delays. All orders are carefully packaged with moisture-retaining wrap and biodegradable padding. Standard shipping is $7.99, with free shipping on orders over $50. Plants are shipped bare-root during dormancy (November-March) and in biodegradable pots during the growing season. We currently ship within Missouri and surrounding states (Kansas, Iowa, Illinois, Arkansas, Oklahoma, Nebraska, Kentucky, Tennessee).",
		},
		{
			Key:   "returns_policy",
			Title: "Returns Policy",
			Body:  "We stand behind every plant we sell. If your seedling arrives damaged or fails to establish within 30 days of planting, contact us with a photo and we will send a replacement or issue a full refund. Due to the living nature of our products, we cannot accept returns of healthy plants. Please inspect your order within 48 hours of delivery and contact us immediately if there are any concerns.",
		},
		{
			Key:   "faq",
			Title: "Frequently Asked Questions",
			Body:  "Q: When is the best time to plant native seedlings in Missouri?\nA: Spring (March-May) and fall (September-October) are ideal planting times. Fall planting allows roots to establish before summer heat.\n\nQ: Do you sell seeds or just seedlings?\nA: We specialize in seedlings (young plants) that give you a head start over seeds. Most of our seedlings are 4-8 weeks old and ready to transplant.\n\nQ: Are your plants treated with pesticides?\nA: No. All our seedlings are grown without neonicotinoids or systemic pesticides, making them safe for pollinators from day one.\n\nQ: How do I know which plants are right for my yard?\nA: Each plant listing includes sunlight, water, and soil requirements. You can also filter by growing conditions. Email us at hello@nativeseedco.local for personalized recommendations.\n\nQ: Do you offer bulk/wholesale pricing?\nA: Yes! For orders of 50+ plants, contact us for wholesale pricing. We work with landscapers, schools, and conservation organizations.",
		},
		{
			Key:   "about_us",
			Title: "About Us",
			Body:  "Missouri Native Seedling Co. was founded in 2020 by a family of gardeners and conservationists in the heart of the Ozarks. Frustrated by the lack of truly local native plant sources, we started growing native seedlings from seed collected within 100 miles of our nursery.\n\nOur mission is simple: make it easy for Missourians to grow native plants. Every plant we sell supports local pollinators, builds healthy soil, and reduces the need for irrigation, fertilizer, and pesticides.\n\nWe grow over 40 species of native wildflowers, grasses, and shrubs on our 5-acre nursery near Rolla, Missouri. Our propagation practices follow the Missouri Prairie Foundation's guidelines for genetic integrity, ensuring our plants maintain the genetic diversity that makes native populations resilient.\n\nWhen you buy from us, you are not just getting a plant. You are joining a community of Missourians working to restore native habitat one yard at a time.",
		},
	}

	stmt, err := db.Prepare(`
		INSERT OR IGNORE INTO site_content_blocks (key, title, body, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
	`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, b := range blocks {
		if _, err := stmt.Exec(b.Key, b.Title, b.Body); err != nil {
			return fmt.Errorf("inserting content block %s: %w", b.Key, err)
		}
	}

	return nil
}

// ===========================================================================
// PASSWORD HASHING (PBKDF2 with SHA-256)
// ===========================================================================

// hashPassword creates a PBKDF2-SHA256 hash of the password with the given salt.
// Uses 100,000 iterations and produces a 32-byte key, returned as hex.
func hashPassword(password, salt string) string {
	iterations := 100000
	keyLen := 32
	key := pbkdf2SHA256([]byte(password), []byte(salt), iterations, keyLen)
	return hex.EncodeToString(key)
}

// verifyPassword checks if the given password matches the stored hash and salt.
func verifyPassword(password, salt, storedHash string) bool {
	computed := hashPassword(password, salt)
	// Constant-time comparison to prevent timing attacks
	return hmac.Equal([]byte(computed), []byte(storedHash))
}

// pbkdf2SHA256 implements PBKDF2 key derivation with HMAC-SHA256.
// This is a stdlib-only implementation avoiding external crypto dependencies.
func pbkdf2SHA256(password, salt []byte, iterations, keyLen int) []byte {
	hmacHash := func(key, data []byte) []byte {
		h := hmac.New(sha256.New, key)
		h.Write(data)
		return h.Sum(nil)
	}

	numBlocks := (keyLen + sha256.Size - 1) / sha256.Size
	result := make([]byte, 0, numBlocks*sha256.Size)

	for block := 1; block <= numBlocks; block++ {
		// U1 = PRF(password, salt || INT_32_BE(block))
		blockBytes := []byte{
			byte(block >> 24),
			byte(block >> 16),
			byte(block >> 8),
			byte(block),
		}
		u := hmacHash(password, append(salt, blockBytes...))
		xor := make([]byte, len(u))
		copy(xor, u)

		// U2..Uc
		for i := 1; i < iterations; i++ {
			u = hmacHash(password, u)
			for j := range xor {
				xor[j] ^= u[j]
			}
		}

		result = append(result, xor...)
	}

	return result[:keyLen]
}

// generateSalt creates a cryptographically random salt for password hashing.
func generateSalt() string {
	return generateRandomString(32)
}

// ===========================================================================
// RANDOM STRING AND TOKEN GENERATION
// ===========================================================================

// generateRandomString produces a cryptographically random hex string of the given byte length.
func generateRandomString(byteLen int) string {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		// Fall back to time-based if crypto/rand fails (should never happen)
		log.Printf("WARNING: crypto/rand failed: %v", err)
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// generateToken creates a URL-safe base64-encoded random token.
func generateToken(byteLen int) string {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		log.Printf("WARNING: crypto/rand failed: %v", err)
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return base64.URLEncoding.EncodeToString(b)
}

// generateOrderNumber creates a human-friendly order number like "NSC-20260722-A3F8".
func generateOrderNumber() string {
	now := time.Now()
	suffix := strings.ToUpper(generateRandomString(2))
	return fmt.Sprintf("NSC-%s-%s", now.Format("20060102"), suffix)
}

// ===========================================================================
// CSRF TOKEN MANAGEMENT
// ===========================================================================

// makeCSRFToken creates a signed CSRF token that includes a timestamp.
func makeCSRFToken(secret string) string {
	nonce := generateRandomString(16)
	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	payload := nonce + "|" + timestamp
	sig := signPayload(payload, secret)
	return base64.URLEncoding.EncodeToString([]byte(payload + "|" + sig))
}

// checkCSRFToken verifies that a CSRF token is valid and not expired (1 hour max).
func checkCSRFToken(token, secret string) bool {
	decoded, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return false
	}

	parts := strings.SplitN(string(decoded), "|", 3)
	if len(parts) != 3 {
		return false
	}

	payload := parts[0] + "|" + parts[1]
	sig := parts[2]

	// Verify signature
	expectedSig := signPayload(payload, secret)
	if !hmac.Equal([]byte(sig), []byte(expectedSig)) {
		return false
	}

	// Verify timestamp (1 hour expiry)
	ts, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return false
	}
	if time.Now().Unix()-ts > 3600 {
		return false
	}

	return true
}

// signPayload creates an HMAC-SHA256 signature of the given payload.
func signPayload(payload, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// ===========================================================================
// SIGNED EXPIRING TOKENS (for email verification, guest order access)
// ===========================================================================

// createSignedToken creates a token with embedded expiry, signed with HMAC-SHA256.
// Format: base64(payload|expiry_unix|hmac_signature)
func createSignedToken(payload string, secret string, duration time.Duration) string {
	expiry := fmt.Sprintf("%d", time.Now().Add(duration).Unix())
	data := payload + "|" + expiry
	sig := signPayload(data, secret)
	token := data + "|" + sig
	return base64.URLEncoding.EncodeToString([]byte(token))
}

// validateSignedToken verifies and extracts the payload from a signed token.
// Returns the payload and true if valid, or empty string and false if invalid/expired.
func validateSignedToken(token, secret string) (string, bool) {
	decoded, err := base64.URLEncoding.DecodeString(token)
	if err != nil {
		return "", false
	}

	parts := strings.SplitN(string(decoded), "|", 3)
	if len(parts) != 3 {
		return "", false
	}

	payload := parts[0]
	expiry := parts[1]
	sig := parts[2]

	// Verify signature
	data := payload + "|" + expiry
	expectedSig := signPayload(data, secret)
	if !hmac.Equal([]byte(sig), []byte(expectedSig)) {
		return "", false
	}

	// Check expiry
	expiryUnix, err := strconv.ParseInt(expiry, 10, 64)
	if err != nil {
		return "", false
	}
	if time.Now().Unix() > expiryUnix {
		return "", false
	}

	return payload, true
}

// ===========================================================================
// SESSION MANAGEMENT
// ===========================================================================

const sessionCookieName = "nsc_session"
const cartCookieName = "nsc_cart"

// createSession creates a new session in the database and returns the token.
func (app *App) createSession(userID int64) (string, error) {
	token := generateToken(32)
	expiresAt := time.Now().Add(app.Config.SessionDuration)

	_, err := app.DB.Exec(
		"INSERT INTO sessions (user_id, token, expires_at) VALUES (?, ?, ?)",
		userID, token, expiresAt,
	)
	if err != nil {
		return "", fmt.Errorf("creating session: %w", err)
	}

	return token, nil
}

// setSessionCookie writes the session cookie to the response.
func (app *App) setSessionCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   app.Config.Environment == "production",
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(app.Config.SessionDuration.Seconds()),
	})
}

// clearSessionCookie removes the session cookie.
func (app *App) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   app.Config.Environment == "production",
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// getUserFromSession retrieves the user associated with the current request's session.
// Returns nil if no valid session exists.
func (app *App) getUserFromSession(r *http.Request) *User {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return nil
	}

	var user User
	err = app.DB.QueryRow(`
		SELECT u.id, u.email, u.password_hash, u.salt, u.name, u.role, u.email_verified, u.created_at,
			u.shipping_address, u.shipping_city, u.shipping_state, u.shipping_zip
		FROM users u
		JOIN sessions s ON s.user_id = u.id
		WHERE s.token = ? AND s.expires_at > ?
	`, cookie.Value, time.Now()).Scan(
		&user.ID, &user.Email, &user.PasswordHash, &user.Salt,
		&user.Name, &user.Role, &user.EmailVerified, &user.CreatedAt,
		&user.ShippingAddress, &user.ShippingCity, &user.ShippingState, &user.ShippingZip,
	)
	if err != nil {
		return nil
	}

	return &user
}

// destroySession removes a session from the database.
func (app *App) destroySession(token string) error {
	_, err := app.DB.Exec("DELETE FROM sessions WHERE token = ?", token)
	return err
}

// cleanExpiredSessions removes all expired sessions from the database.
func (app *App) cleanExpiredSessions() {
	_, err := app.DB.Exec("DELETE FROM sessions WHERE expires_at < ?", time.Now())
	if err != nil {
		log.Printf("Error cleaning expired sessions: %v", err)
	}
}

// getCurrentUser is a convenience alias for getUserFromSession.
func (app *App) getCurrentUser(r *http.Request) *User {
	return app.getUserFromSession(r)
}

// generateCSRFToken generates a CSRF token using the app's CSRF secret.
func (app *App) generateCSRFToken() string {
	return makeCSRFToken(app.Config.CSRFSecret)
}

// validateCSRFToken validates a CSRF token using the app's CSRF secret.
func (app *App) validateCSRFToken(token string) bool {
	return checkCSRFToken(token, app.Config.CSRFSecret)
}

// getOrCreateCartToken returns the cart session token from cookie or creates a new one.
func (app *App) getOrCreateCartToken(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(cartCookieName)
	if err == nil && cookie.Value != "" {
		return cookie.Value
	}

	token := generateToken(24)
	http.SetCookie(w, &http.Cookie{
		Name:     cartCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   app.Config.Environment == "production",
		SameSite: http.SameSiteLaxMode,
		MaxAge:   86400 * 30, // 30 days
	})
	return token
}

// ===========================================================================
// EMAIL SENDING
// ===========================================================================

// EmailMessage represents an email to be sent.
type EmailMessage struct {
	To      string
	Subject string
	Body    string
	IsHTML  bool
}

// SendEmail sends an email via SMTP. Silently skips if SMTP is not configured.
func (app *App) SendEmail(msg EmailMessage) error {
	if !app.Config.SMTPEnabled {
		log.Printf("Email skipped (SMTP not configured): to=%s subject=%s", msg.To, msg.Subject)
		return nil
	}

	from := app.Config.SMTPFrom
	addr := app.Config.SMTPHost + ":" + app.Config.SMTPPort

	contentType := "text/plain"
	if msg.IsHTML {
		contentType = "text/html"
	}

	headers := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: %s; charset=\"UTF-8\"\r\n\r\n",
		from, msg.To, msg.Subject, contentType)

	body := headers + msg.Body

	auth := smtp.PlainAuth("", app.Config.SMTPUsername, app.Config.SMTPPassword, app.Config.SMTPHost)

	err := smtp.SendMail(addr, auth, from, []string{msg.To}, []byte(body))
	if err != nil {
		log.Printf("Failed to send email to %s: %v", msg.To, err)
		return fmt.Errorf("sending email: %w", err)
	}

	log.Printf("Email sent: to=%s subject=%s", msg.To, msg.Subject)
	return nil
}

// SendOrderConfirmation sends an order confirmation email.
func (app *App) SendOrderConfirmation(order *Order) {
	subject := fmt.Sprintf("Order Confirmed - %s", order.OrderNumber)
	body := fmt.Sprintf(`Thank you for your order from %s!

Order Number: %s
Total: %s

Shipping to:
%s
%s
%s, %s %s

We'll send you a shipping notification when your plants are on their way.

Thank you for supporting native plants!
- %s`,
		app.Config.StoreName,
		order.OrderNumber,
		order.TotalFormatted(),
		order.ShippingName,
		order.ShippingAddress,
		order.ShippingCity, order.ShippingState, order.ShippingZip,
		app.Config.StoreName,
	)

	err := app.SendEmail(EmailMessage{
		To:      order.Email,
		Subject: subject,
		Body:    body,
	})
	if err != nil {
		log.Printf("Failed to send order confirmation for %s: %v", order.OrderNumber, err)
	}
}

// SendShippingNotification sends a shipping notification email.
func (app *App) SendShippingNotification(order *Order, trackingNote string) {
	subject := fmt.Sprintf("Your Order %s Has Shipped!", order.OrderNumber)
	body := fmt.Sprintf(`Great news! Your order from %s is on its way.

Order Number: %s
%s

Your plants have been carefully packaged and are headed to:
%s
%s, %s %s

Plant Care Reminder:
- Unpack immediately upon arrival
- Water thoroughly after planting
- Plant in the evening or on a cloudy day to reduce transplant shock

Thank you for growing native!
- %s`,
		app.Config.StoreName,
		order.OrderNumber,
		trackingNote,
		order.ShippingName,
		order.ShippingCity, order.ShippingState, order.ShippingZip,
		app.Config.StoreName,
	)

	err := app.SendEmail(EmailMessage{
		To:      order.Email,
		Subject: subject,
		Body:    body,
	})
	if err != nil {
		log.Printf("Failed to send shipping notification for %s: %v", order.OrderNumber, err)
	}
}

// SendEmailVerification sends an email verification link.
func (app *App) SendEmailVerification(email, token string) {
	verifyURL := fmt.Sprintf("%s/verify-email?token=%s", app.Config.BaseURL, url.QueryEscape(token))
	subject := fmt.Sprintf("Verify Your Email - %s", app.Config.StoreName)
	body := fmt.Sprintf(`Welcome to %s!

Please verify your email address by clicking the link below:

%s

This link expires in 24 hours.

If you did not create an account, please ignore this email.

- %s`,
		app.Config.StoreName,
		verifyURL,
		app.Config.StoreName,
	)

	err := app.SendEmail(EmailMessage{
		To:      email,
		Subject: subject,
		Body:    body,
	})
	if err != nil {
		log.Printf("Failed to send verification email to %s: %v", email, err)
	}
}

// SendGuestOrderLink sends a link for guests to track their order.
func (app *App) SendGuestOrderLink(email, orderNumber, token string) {
	trackURL := fmt.Sprintf("%s/order/track?token=%s", app.Config.BaseURL, url.QueryEscape(token))
	subject := fmt.Sprintf("Track Your Order %s - %s", orderNumber, app.Config.StoreName)
	body := fmt.Sprintf(`Thank you for your order!

You can track your order status at any time using this link:

%s

This link is valid for 90 days.

Order Number: %s

- %s`,
		trackURL,
		orderNumber,
		app.Config.StoreName,
	)

	err := app.SendEmail(EmailMessage{
		To:      email,
		Subject: subject,
		Body:    body,
	})
	if err != nil {
		log.Printf("Failed to send guest order link to %s: %v", email, err)
	}
}

// ===========================================================================
// STRIPE INTEGRATION (Direct HTTP - No SDK)
// ===========================================================================

// StripeCheckoutSession represents the response from creating a Stripe Checkout Session.
type StripeCheckoutSession struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

// StripeEvent represents a Stripe webhook event.
type StripeEvent struct {
	ID   string          `json:"id"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// StripeEventData holds the object from a Stripe event.
type StripeEventData struct {
	Object json.RawMessage `json:"object"`
}

// StripeCheckoutSessionCompleted holds fields from a checkout.session.completed event.
type StripeCheckoutSessionCompleted struct {
	ID            string `json:"id"`
	PaymentIntent string `json:"payment_intent"`
	AmountTotal   int64  `json:"amount_total"`
	CustomerEmail string `json:"customer_email"`
	PaymentStatus string `json:"payment_status"`
	Metadata      map[string]string `json:"metadata"`
}

// CreateStripeCheckoutSession creates a Stripe Checkout Session for the given order.
func (app *App) CreateStripeCheckoutSession(order *Order, items []OrderItem) (*StripeCheckoutSession, error) {
	if app.Config.StripeSecretKey == "" {
		return nil, fmt.Errorf("Stripe is not configured")
	}

	formData := url.Values{}
	formData.Set("mode", "payment")
	formData.Set("success_url", fmt.Sprintf("%s/order/success?session_id={CHECKOUT_SESSION_ID}", app.Config.BaseURL))
	formData.Set("cancel_url", fmt.Sprintf("%s/cart", app.Config.BaseURL))
	formData.Set("customer_email", order.Email)
	formData.Set("metadata[order_id]", fmt.Sprintf("%d", order.ID))
	formData.Set("metadata[order_number]", order.OrderNumber)

	// Add line items
	for i, item := range items {
		prefix := fmt.Sprintf("line_items[%d]", i)
		formData.Set(prefix+"[price_data][currency]", "usd")
		formData.Set(prefix+"[price_data][unit_amount]", fmt.Sprintf("%d", item.PriceCents))
		formData.Set(prefix+"[price_data][product_data][name]", item.ProductName)
		formData.Set(prefix+"[quantity]", fmt.Sprintf("%d", item.Quantity))
	}

	// Add shipping as a line item if applicable
	if order.ShippingCents > 0 {
		idx := len(items)
		prefix := fmt.Sprintf("line_items[%d]", idx)
		formData.Set(prefix+"[price_data][currency]", "usd")
		formData.Set(prefix+"[price_data][unit_amount]", fmt.Sprintf("%d", order.ShippingCents))
		formData.Set(prefix+"[price_data][product_data][name]", "Shipping")
		formData.Set(prefix+"[quantity]", "1")
	}

	// Add tax as a line item if applicable
	if order.TaxCents > 0 {
		idx := len(items)
		if order.ShippingCents > 0 {
			idx++
		}
		prefix := fmt.Sprintf("line_items[%d]", idx)
		formData.Set(prefix+"[price_data][currency]", "usd")
		formData.Set(prefix+"[price_data][unit_amount]", fmt.Sprintf("%d", order.TaxCents))
		formData.Set(prefix+"[price_data][product_data][name]", "Sales Tax")
		formData.Set(prefix+"[quantity]", "1")
	}

	req, err := http.NewRequest("POST", "https://api.stripe.com/v1/checkout/sessions", strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+app.Config.StripeSecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Stripe-Version", "2023-10-16")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("stripe API request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading stripe response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("stripe API error (status %d): %s", resp.StatusCode, string(body))
	}

	var session StripeCheckoutSession
	if err := json.Unmarshal(body, &session); err != nil {
		return nil, fmt.Errorf("parsing stripe response: %w", err)
	}

	return &session, nil
}

// VerifyStripeWebhookSignature verifies the Stripe webhook HMAC-SHA256 signature.
// Returns the event payload if valid, or an error if verification fails.
func (app *App) VerifyStripeWebhookSignature(payload []byte, sigHeader string) (*StripeEvent, error) {
	if app.Config.StripeWebhookSecret == "" {
		return nil, fmt.Errorf("webhook secret not configured")
	}

	// Parse the Stripe-Signature header
	// Format: t=timestamp,v1=signature[,v0=signature]
	var timestamp string
	var signatures []string

	parts := strings.Split(sigHeader, ",")
	for _, part := range parts {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			timestamp = kv[1]
		case "v1":
			signatures = append(signatures, kv[1])
		}
	}

	if timestamp == "" || len(signatures) == 0 {
		return nil, fmt.Errorf("invalid signature header format")
	}

	// Verify timestamp tolerance (5 minutes)
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid timestamp: %w", err)
	}
	if abs(time.Now().Unix()-ts) > 300 {
		return nil, fmt.Errorf("webhook timestamp too old or too new")
	}

	// Compute expected signature
	signedPayload := timestamp + "." + string(payload)
	mac := hmac.New(sha256.New, []byte(app.Config.StripeWebhookSecret))
	mac.Write([]byte(signedPayload))
	expectedSig := hex.EncodeToString(mac.Sum(nil))

	// Check if any provided signature matches
	verified := false
	for _, sig := range signatures {
		if hmac.Equal([]byte(sig), []byte(expectedSig)) {
			verified = true
			break
		}
	}

	if !verified {
		return nil, fmt.Errorf("webhook signature verification failed")
	}

	// Parse the event
	var event StripeEvent
	if err := json.Unmarshal(payload, &event); err != nil {
		return nil, fmt.Errorf("parsing webhook event: %w", err)
	}

	return &event, nil
}

// RetrieveStripeSession retrieves a Checkout Session from Stripe by ID.
func (app *App) RetrieveStripeSession(sessionID string) (*StripeCheckoutSessionCompleted, error) {
	if app.Config.StripeSecretKey == "" {
		return nil, fmt.Errorf("Stripe is not configured")
	}

	reqURL := fmt.Sprintf("https://api.stripe.com/v1/checkout/sessions/%s", url.PathEscape(sessionID))
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+app.Config.StripeSecretKey)
	req.Header.Set("Stripe-Version", "2023-10-16")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("stripe API request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading stripe response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("stripe API error (status %d): %s", resp.StatusCode, string(body))
	}

	var session StripeCheckoutSessionCompleted
	if err := json.Unmarshal(body, &session); err != nil {
		return nil, fmt.Errorf("parsing stripe response: %w", err)
	}

	return &session, nil
}

// CreateStripeRefund issues a refund for a payment intent.
func (app *App) CreateStripeRefund(paymentIntentID string, amountCents int64) error {
	if app.Config.StripeSecretKey == "" {
		return fmt.Errorf("Stripe is not configured")
	}

	formData := url.Values{}
	formData.Set("payment_intent", paymentIntentID)
	if amountCents > 0 {
		formData.Set("amount", fmt.Sprintf("%d", amountCents))
	}

	req, err := http.NewRequest("POST", "https://api.stripe.com/v1/refunds", strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}

	req.Header.Set("Authorization", "Bearer "+app.Config.StripeSecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Stripe-Version", "2023-10-16")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("stripe API request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("stripe refund error (status %d): %s", resp.StatusCode, string(body))
	}

	return nil
}

// ===========================================================================
// USPS ADDRESS VALIDATION (API v3)
// ===========================================================================

var (
	uspsToken       string
	uspsTokenExpiry time.Time
	uspsTokenMu     sync.Mutex
)

func (app *App) getUSPSToken() (string, error) {
	uspsTokenMu.Lock()
	defer uspsTokenMu.Unlock()

	if uspsToken != "" && time.Now().Before(uspsTokenExpiry) {
		return uspsToken, nil
	}

	formData := url.Values{}
	formData.Set("grant_type", "client_credentials")
	formData.Set("client_id", app.Config.USPSClientID)
	formData.Set("client_secret", app.Config.USPSClientSecret)

	req, err := http.NewRequest("POST", "https://apis.usps.com/oauth2/v3/token", strings.NewReader(formData.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("USPS OAuth error (status %d): %s", resp.StatusCode, string(body))
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		return "", err
	}

	uspsToken = tokenResp.AccessToken
	uspsTokenExpiry = time.Now().Add(time.Duration(tokenResp.ExpiresIn-60) * time.Second)
	return uspsToken, nil
}

type USPSAddress struct {
	StreetAddress string `json:"streetAddress"`
	City          string `json:"city"`
	State         string `json:"state"`
	ZIPCode       string `json:"ZIPCode"`
	ZIPPlus4      string `json:"ZIPPlus4"`
}

type USPSValidationResponse struct {
	Address USPSAddress `json:"address"`
}

func (app *App) validateUSPSAddress(street, city, state, zip string) (*USPSAddress, error) {
	token, err := app.getUSPSToken()
	if err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("streetAddress", street)
	params.Set("city", city)
	params.Set("state", state)
	params.Set("ZIPCode", zip)

	reqURL := "https://apis.usps.com/addresses/v3/address?" + params.Encode()
	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("USPS validation error (status %d): %s", resp.StatusCode, string(body))
	}

	var result USPSValidationResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, err
	}

	return &result.Address, nil
}

func (app *App) handleAPIValidateAddress(w http.ResponseWriter, r *http.Request) {
	if app.Config.USPSClientID == "" || app.Config.USPSClientSecret == "" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"enabled": false})
		return
	}

	street := r.URL.Query().Get("street")
	city := r.URL.Query().Get("city")
	state := r.URL.Query().Get("state")
	zip := r.URL.Query().Get("zip")

	if street == "" || city == "" || state == "" || zip == "" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "All address fields are required"})
		return
	}

	addr, err := app.validateUSPSAddress(street, city, state, zip)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"error": "Could not validate address", "detail": err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"enabled": true,
		"address": addr,
	})
}

// ===========================================================================
// UTILITY HELPERS
// ===========================================================================

// abs returns the absolute value of an int64.
func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// slugify converts a string to a URL-friendly slug.
func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var result []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			result = append(result, c)
		} else if c == ' ' || c == '-' || c == '_' {
			if len(result) > 0 && result[len(result)-1] != '-' {
				result = append(result, '-')
			}
		}
	}
	// Trim trailing dash
	if len(result) > 0 && result[len(result)-1] == '-' {
		result = result[:len(result)-1]
	}
	return string(result)
}

// formatCents converts cents to a dollar string.
func formatCents(cents int64) string {
	return fmt.Sprintf("$%.2f", float64(cents)/100.0)
}

// calculateTax computes tax on a subtotal.
func calculateTax(subtotalCents int64, taxRate float64) int64 {
	return int64(float64(subtotalCents) * taxRate)
}

// calculateShipping determines shipping cost based on subtotal.
func (app *App) calculateShipping(subtotalCents int64) int64 {
	if subtotalCents >= app.Config.FreeShipMinimum {
		return 0
	}
	return app.Config.ShippingCents
}

// sanitizeInput performs basic sanitization of user input.
func sanitizeInput(s string) string {
	s = strings.TrimSpace(s)
	// Remove null bytes
	s = strings.ReplaceAll(s, "\x00", "")
	return s
}

// isValidEmail performs basic email validation.
func isValidEmail(email string) bool {
	if len(email) < 5 || len(email) > 254 {
		return false
	}
	parts := strings.SplitN(email, "@", 2)
	if len(parts) != 2 {
		return false
	}
	if len(parts[0]) == 0 || len(parts[1]) < 3 {
		return false
	}
	if !strings.Contains(parts[1], ".") {
		return false
	}
	return true
}

// isValidZip checks if a string looks like a US ZIP code.
func isValidZip(zip string) bool {
	zip = strings.TrimSpace(zip)
	if len(zip) == 5 {
		for _, c := range zip {
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	if len(zip) == 10 && zip[5] == '-' {
		for i, c := range zip {
			if i == 5 {
				continue
			}
			if c < '0' || c > '9' {
				return false
			}
		}
		return true
	}
	return false
}

// validStates contains US state abbreviations for validation.
var validStates = map[string]bool{
	"AL": true, "AK": true, "AZ": true, "AR": true, "CA": true,
	"CO": true, "CT": true, "DE": true, "FL": true, "GA": true,
	"HI": true, "ID": true, "IL": true, "IN": true, "IA": true,
	"KS": true, "KY": true, "LA": true, "ME": true, "MD": true,
	"MA": true, "MI": true, "MN": true, "MS": true, "MO": true,
	"MT": true, "NE": true, "NV": true, "NH": true, "NJ": true,
	"NM": true, "NY": true, "NC": true, "ND": true, "OH": true,
	"OK": true, "OR": true, "PA": true, "RI": true, "SC": true,
	"SD": true, "TN": true, "TX": true, "UT": true, "VT": true,
	"VA": true, "WA": true, "WV": true, "WI": true, "WY": true,
	"DC": true,
}

// ===========================================================================
// BACKGROUND TASKS
// ===========================================================================

// startBackgroundTasks launches periodic maintenance goroutines.
func (app *App) startBackgroundTasks() {
	// Clean expired sessions every hour
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			app.cleanExpiredSessions()
			app.cleanExpiredCarts()
		}
	}()
}

// cleanExpiredCarts removes carts older than 30 days with no user association.
func (app *App) cleanExpiredCarts() {
	cutoff := time.Now().Add(-30 * 24 * time.Hour)
	result, err := app.DB.Exec(`
		DELETE FROM carts
		WHERE user_id IS NULL
		AND updated_at < ?
	`, cutoff)
	if err != nil {
		log.Printf("Error cleaning expired carts: %v", err)
		return
	}
	if rows, _ := result.RowsAffected(); rows > 0 {
		log.Printf("Cleaned %d expired anonymous carts", rows)
	}
}

// ===========================================================================
// CONTENT BLOCK HELPERS
// ===========================================================================

// getContentBlock retrieves a site content block by key.
func (app *App) getContentBlock(key string) string {
	var body string
	err := app.DB.QueryRow("SELECT body FROM site_content_blocks WHERE key = ?", key).Scan(&body)
	if err != nil {
		return ""
	}
	return body
}

// getContentBlockTitle retrieves the title for a content block.
func (app *App) getContentBlockTitle(key string) string {
	var title string
	err := app.DB.QueryRow("SELECT title FROM site_content_blocks WHERE key = ?", key).Scan(&title)
	if err != nil {
		return ""
	}
	return title
}

// getAllContentBlocks retrieves all site content blocks.
func (app *App) getAllContentBlocks() ([]SiteContentBlock, error) {
	rows, err := app.DB.Query("SELECT id, key, title, body, updated_at FROM site_content_blocks ORDER BY key")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var blocks []SiteContentBlock
	for rows.Next() {
		var b SiteContentBlock
		if err := rows.Scan(&b.ID, &b.Key, &b.Title, &b.Body, &b.UpdatedAt); err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	return blocks, rows.Err()
}

// ===========================================================================
// INVENTORY MANAGEMENT
// ===========================================================================

// reserveStock decreases product stock and records an inventory event.
// Returns an error if insufficient stock.
func (app *App) reserveStock(productID int64, quantity int, orderID int64) error {
	app.mu.Lock()
	defer app.mu.Unlock()

	var currentStock int
	err := app.DB.QueryRow("SELECT stock FROM products WHERE id = ?", productID).Scan(&currentStock)
	if err != nil {
		return fmt.Errorf("checking stock: %w", err)
	}

	if currentStock < quantity {
		return fmt.Errorf("insufficient stock (available: %d, requested: %d)", currentStock, quantity)
	}

	_, err = app.DB.Exec("UPDATE products SET stock = stock - ? WHERE id = ?", quantity, productID)
	if err != nil {
		return fmt.Errorf("updating stock: %w", err)
	}

	_, err = app.DB.Exec(
		"INSERT INTO inventory_events (product_id, delta, reason, order_id) VALUES (?, ?, 'sale', ?)",
		productID, -quantity, orderID,
	)
	if err != nil {
		return fmt.Errorf("recording inventory event: %w", err)
	}

	return nil
}

// restoreStock increases product stock (e.g., on cancellation) and records an event.
func (app *App) restoreStock(productID int64, quantity int, orderID int64) error {
	app.mu.Lock()
	defer app.mu.Unlock()

	_, err := app.DB.Exec("UPDATE products SET stock = stock + ? WHERE id = ?", quantity, productID)
	if err != nil {
		return fmt.Errorf("restoring stock: %w", err)
	}

	_, err = app.DB.Exec(
		"INSERT INTO inventory_events (product_id, delta, reason, order_id) VALUES (?, ?, 'cancellation', ?)",
		productID, quantity, orderID,
	)
	if err != nil {
		return fmt.Errorf("recording inventory event: %w", err)
	}

	return nil
}

// ===========================================================================
// TEMPLATE DATA
// ===========================================================================

type PageData struct {
	Title       string
	User        *User
	CartCount   int
	CSRFToken   string
	Flash       string
	FlashType   string
	Content     interface{}
	Config      *Config
}

type HomeData struct {
	HeroTitle    string
	HeroSubtitle string
	TrustMessage string
	NativeSpotlight []Product
	Seasonal     []Product
}

type CatalogData struct {
	Products []Product
	Query    string
	Native   string
	Sunlight string
	Water    string
	Bloom    string
	Total    int
}

type ProductPageData struct {
	Product Product
}

type CartPageData struct {
	Cart *Cart
}

type CheckoutData struct {
	Cart *Cart
}

type OrderData struct {
	Order Order
}

type AccountData struct {
	Orders []Order
}

type TrackData struct {
	Order *Order
}

type AdminDashData struct {
	OrdersToday    int
	LowStockItems  int
	PendingOrders  int
	RecentOrders   []Order
	TotalRevenue   int64
}

type AdminProductsData struct {
	Products []Product
}

type AdminProductForm struct {
	Product *Product
	IsEdit  bool
}

type AdminOrdersData struct {
	Orders []Order
	Status string
}

type AdminOrderDetail struct {
	Order Order
}

type AdminContentData struct {
	Blocks []SiteContentBlock
}

type AdminContentEdit struct {
	Block SiteContentBlock
}

// ===========================================================================
// MIDDLEWARE
// ===========================================================================

func (app *App) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := app.getCurrentUser(r)
		if user == nil {
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.Path), http.StatusSeeOther)
			return
		}
		next(w, r)
	}
}

func (app *App) withAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user := app.getCurrentUser(r)
		if user == nil || user.Role != "admin" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (app *App) withCSRF(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" || r.Method == "PUT" || r.Method == "DELETE" {
			token := r.FormValue("csrf_token")
			if token == "" {
				token = r.Header.Get("X-CSRF-Token")
			}
			if !app.validateCSRFToken(token) {
				http.Error(w, "Invalid CSRF token", http.StatusForbidden)
				return
			}
		}
		next(w, r)
	}
}

// ===========================================================================
// FLASH MESSAGES
// ===========================================================================

func (app *App) setFlash(w http.ResponseWriter, msg, flashType string) {
	http.SetCookie(w, &http.Cookie{
		Name:     "flash",
		Value:    url.QueryEscape(flashType + "|" + msg),
		Path:     "/",
		MaxAge:   10,
		HttpOnly: true,
	})
}

func (app *App) getFlash(w http.ResponseWriter, r *http.Request) (string, string) {
	c, err := r.Cookie("flash")
	if err != nil {
		return "", ""
	}
	http.SetCookie(w, &http.Cookie{Name: "flash", Path: "/", MaxAge: -1})
	val, _ := url.QueryUnescape(c.Value)
	parts := strings.SplitN(val, "|", 2)
	if len(parts) == 2 {
		return parts[1], parts[0]
	}
	return val, "info"
}

// ===========================================================================
// PAGE DATA HELPER
// ===========================================================================

func (app *App) newPageData(w http.ResponseWriter, r *http.Request, title string) PageData {
	flash, flashType := app.getFlash(w, r)
	user := app.getCurrentUser(r)
	cartCount := app.getCartItemCount(r)
	return PageData{
		Title:     title,
		User:      user,
		CartCount: cartCount,
		CSRFToken: app.generateCSRFToken(),
		Flash:     flash,
		FlashType: flashType,
		Config:    app.Config,
	}
}

func (app *App) getCartItemCount(r *http.Request) int {
	cart := app.getOrCreateCart(r, nil)
	if cart == nil {
		return 0
	}
	var count int
	app.DB.QueryRow("SELECT COALESCE(SUM(quantity), 0) FROM cart_items WHERE cart_id = ?", cart.ID).Scan(&count)
	return count
}

// ===========================================================================
// CART HELPERS
// ===========================================================================

func (app *App) getOrCreateCart(r *http.Request, w http.ResponseWriter) *Cart {
	user := app.getCurrentUser(r)

	if user != nil {
		var cart Cart
		err := app.DB.QueryRow("SELECT id, user_id, session_token, created_at, updated_at FROM carts WHERE user_id = ?", user.ID).
			Scan(&cart.ID, &cart.UserID, &cart.SessionToken, &cart.CreatedAt, &cart.UpdatedAt)
		if err == nil {
			return &cart
		}
		if w != nil {
			res, err := app.DB.Exec("INSERT INTO carts (user_id, session_token) VALUES (?, '')", user.ID)
			if err == nil {
				cart.ID, _ = res.LastInsertId()
				cart.UserID = sql.NullInt64{Int64: user.ID, Valid: true}
				return &cart
			}
		}
		return nil
	}

	token := app.getCartToken(r)
	if token != "" {
		var cart Cart
		err := app.DB.QueryRow("SELECT id, user_id, session_token, created_at, updated_at FROM carts WHERE session_token = ?", token).
			Scan(&cart.ID, &cart.UserID, &cart.SessionToken, &cart.CreatedAt, &cart.UpdatedAt)
		if err == nil {
			return &cart
		}
	}

	if w != nil {
		token = generateRandomString(32)
		http.SetCookie(w, &http.Cookie{
			Name:     "cart_token",
			Value:    token,
			Path:     "/",
			MaxAge:   86400 * 30,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
		res, err := app.DB.Exec("INSERT INTO carts (session_token) VALUES (?)", token)
		if err == nil {
			var cart Cart
			cart.ID, _ = res.LastInsertId()
			cart.SessionToken = token
			return &cart
		}
	}

	return nil
}

func (app *App) getCartToken(r *http.Request) string {
	c, err := r.Cookie("cart_token")
	if err != nil {
		return ""
	}
	return c.Value
}

func (app *App) getCartWithItems(r *http.Request, w http.ResponseWriter) *Cart {
	cart := app.getOrCreateCart(r, w)
	if cart == nil {
		return nil
	}
	rows, err := app.DB.Query(`
		SELECT ci.id, ci.cart_id, ci.product_id, ci.quantity,
			p.name, p.price_cents, p.image_path, p.slug, p.stock
		FROM cart_items ci
		JOIN products p ON p.id = ci.product_id
		WHERE ci.cart_id = ?
	`, cart.ID)
	if err != nil {
		return cart
	}
	defer rows.Close()
	for rows.Next() {
		var item CartItem
		rows.Scan(&item.ID, &item.CartID, &item.ProductID, &item.Quantity,
			&item.ProductName, &item.PriceCents, &item.ImagePath, &item.Slug, &item.Stock)
		cart.Items = append(cart.Items, item)
	}
	return cart
}

func (app *App) mergeCartOnLogin(userID int64, r *http.Request) {
	anonToken := app.getCartToken(r)
	if anonToken == "" {
		return
	}
	var anonCartID int64
	err := app.DB.QueryRow("SELECT id FROM carts WHERE session_token = ? AND user_id IS NULL", anonToken).Scan(&anonCartID)
	if err != nil {
		return
	}
	var userCartID int64
	err = app.DB.QueryRow("SELECT id FROM carts WHERE user_id = ?", userID).Scan(&userCartID)
	if err != nil {
		app.DB.Exec("UPDATE carts SET user_id = ?, session_token = '' WHERE id = ?", userID, anonCartID)
		return
	}
	rows, _ := app.DB.Query("SELECT product_id, quantity FROM cart_items WHERE cart_id = ?", anonCartID)
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var pid int64
			var qty int
			rows.Scan(&pid, &qty)
			var existing int
			app.DB.QueryRow("SELECT quantity FROM cart_items WHERE cart_id = ? AND product_id = ?", userCartID, pid).Scan(&existing)
			if existing > 0 {
				app.DB.Exec("UPDATE cart_items SET quantity = quantity + ? WHERE cart_id = ? AND product_id = ?", qty, userCartID, pid)
			} else {
				app.DB.Exec("INSERT INTO cart_items (cart_id, product_id, quantity) VALUES (?, ?, ?)", userCartID, pid, qty)
			}
		}
	}
	app.DB.Exec("DELETE FROM cart_items WHERE cart_id = ?", anonCartID)
	app.DB.Exec("DELETE FROM carts WHERE id = ?", anonCartID)
}

// ===========================================================================
// PRODUCT QUERIES
// ===========================================================================

func (app *App) getProducts(native, sunlight, water, bloom, search string) ([]Product, error) {
	query := "SELECT id, name, slug, description, price_cents, stock, image_path, is_native, sunlight, water_needs, bloom_season, height, care_notes, active, created_at FROM products WHERE active = 1"
	var args []interface{}

	if native == "native" {
		query += " AND is_native = 1"
	} else if native == "nonnative" {
		query += " AND is_native = 0"
	}
	if sunlight != "" {
		query += " AND sunlight = ?"
		args = append(args, sunlight)
	}
	if water != "" {
		query += " AND water_needs = ?"
		args = append(args, water)
	}
	if bloom != "" {
		query += " AND bloom_season = ?"
		args = append(args, bloom)
	}
	if search != "" {
		query += " AND (name LIKE ? OR description LIKE ?)"
		s := "%" + search + "%"
		args = append(args, s, s)
	}
	query += " ORDER BY is_native DESC, name ASC"

	rows, err := app.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var products []Product
	for rows.Next() {
		var p Product
		rows.Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.PriceCents, &p.Stock, &p.ImagePath,
			&p.IsNative, &p.Sunlight, &p.WaterNeeds, &p.BloomSeason, &p.Height, &p.CareNotes, &p.Active, &p.CreatedAt)
		products = append(products, p)
	}
	return products, rows.Err()
}

func (app *App) getProductBySlug(slug string) (*Product, error) {
	var p Product
	err := app.DB.QueryRow(`
		SELECT id, name, slug, description, price_cents, stock, image_path, is_native, sunlight,
			water_needs, bloom_season, height, care_notes, active, created_at
		FROM products WHERE slug = ? AND active = 1`, slug).
		Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.PriceCents, &p.Stock, &p.ImagePath,
			&p.IsNative, &p.Sunlight, &p.WaterNeeds, &p.BloomSeason, &p.Height, &p.CareNotes, &p.Active, &p.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (app *App) getProductByID(id int64) (*Product, error) {
	var p Product
	err := app.DB.QueryRow(`
		SELECT id, name, slug, description, price_cents, stock, image_path, is_native, sunlight,
			water_needs, bloom_season, height, care_notes, active, created_at
		FROM products WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.PriceCents, &p.Stock, &p.ImagePath,
			&p.IsNative, &p.Sunlight, &p.WaterNeeds, &p.BloomSeason, &p.Height, &p.CareNotes, &p.Active, &p.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// ===========================================================================
// ORDER QUERIES
// ===========================================================================

func (app *App) getOrderByNumber(orderNumber string) (*Order, error) {
	var o Order
	err := app.DB.QueryRow(`
		SELECT id, user_id, email, order_number, status, subtotal_cents, shipping_cents, tax_cents,
			total_cents, shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip,
			stripe_session_id, stripe_payment_id, guest_token, notes, created_at, updated_at
		FROM orders WHERE order_number = ?`, orderNumber).
		Scan(&o.ID, &o.UserID, &o.Email, &o.OrderNumber, &o.Status, &o.SubtotalCents, &o.ShippingCents,
			&o.TaxCents, &o.TotalCents, &o.ShippingName, &o.ShippingAddress, &o.ShippingCity,
			&o.ShippingState, &o.ShippingZip, &o.StripeSessionID, &o.StripePaymentID, &o.GuestToken,
			&o.Notes, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	app.loadOrderItems(&o)
	app.loadOrderStatusEvents(&o)
	return &o, nil
}

func (app *App) getOrderByID(id int64) (*Order, error) {
	var o Order
	err := app.DB.QueryRow(`
		SELECT id, user_id, email, order_number, status, subtotal_cents, shipping_cents, tax_cents,
			total_cents, shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip,
			stripe_session_id, stripe_payment_id, guest_token, notes, created_at, updated_at
		FROM orders WHERE id = ?`, id).
		Scan(&o.ID, &o.UserID, &o.Email, &o.OrderNumber, &o.Status, &o.SubtotalCents, &o.ShippingCents,
			&o.TaxCents, &o.TotalCents, &o.ShippingName, &o.ShippingAddress, &o.ShippingCity,
			&o.ShippingState, &o.ShippingZip, &o.StripeSessionID, &o.StripePaymentID, &o.GuestToken,
			&o.Notes, &o.CreatedAt, &o.UpdatedAt)
	if err != nil {
		return nil, err
	}
	app.loadOrderItems(&o)
	app.loadOrderStatusEvents(&o)
	return &o, nil
}

func (app *App) loadOrderItems(o *Order) {
	rows, err := app.DB.Query("SELECT id, order_id, product_id, product_name, price_cents, quantity FROM order_items WHERE order_id = ?", o.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var item OrderItem
		rows.Scan(&item.ID, &item.OrderID, &item.ProductID, &item.ProductName, &item.PriceCents, &item.Quantity)
		o.Items = append(o.Items, item)
	}
}

func (app *App) loadOrderStatusEvents(o *Order) {
	rows, err := app.DB.Query("SELECT id, order_id, status, note, created_at FROM order_status_events WHERE order_id = ? ORDER BY created_at ASC", o.ID)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var ev OrderStatusEvent
		rows.Scan(&ev.ID, &ev.OrderID, &ev.Status, &ev.Note, &ev.CreatedAt)
		o.StatusEvents = append(o.StatusEvents, ev)
	}
}

func (app *App) getUserOrders(userID int64) ([]Order, error) {
	rows, err := app.DB.Query(`
		SELECT id, user_id, email, order_number, status, subtotal_cents, shipping_cents, tax_cents,
			total_cents, shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip,
			stripe_session_id, stripe_payment_id, guest_token, notes, created_at, updated_at
		FROM orders WHERE user_id = ? ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var orders []Order
	for rows.Next() {
		var o Order
		rows.Scan(&o.ID, &o.UserID, &o.Email, &o.OrderNumber, &o.Status, &o.SubtotalCents, &o.ShippingCents,
			&o.TaxCents, &o.TotalCents, &o.ShippingName, &o.ShippingAddress, &o.ShippingCity,
			&o.ShippingState, &o.ShippingZip, &o.StripeSessionID, &o.StripePaymentID, &o.GuestToken,
			&o.Notes, &o.CreatedAt, &o.UpdatedAt)
		orders = append(orders, o)
	}
	return orders, rows.Err()
}

var validTransitions = map[string][]string{
	"new":                       {"fulfillment_in_progress"},
	"fulfillment_in_progress":   {"fulfilled"},
	"fulfilled":                 {"shipped"},
	"shipped":                   {"completed"},
}

func isValidTransition(from, to string) bool {
	allowed, ok := validTransitions[from]
	if !ok {
		return false
	}
	for _, s := range allowed {
		if s == to {
			return true
		}
	}
	return false
}

func (app *App) updateOrderStatus(orderID int64, newStatus, note string) error {
	var currentStatus string
	err := app.DB.QueryRow("SELECT status FROM orders WHERE id = ?", orderID).Scan(&currentStatus)
	if err != nil {
		return err
	}
	if !isValidTransition(currentStatus, newStatus) {
		return fmt.Errorf("invalid transition from %s to %s", currentStatus, newStatus)
	}
	_, err = app.DB.Exec("UPDATE orders SET status = ?, updated_at = ? WHERE id = ?", newStatus, time.Now(), orderID)
	if err != nil {
		return err
	}
	_, err = app.DB.Exec("INSERT INTO order_status_events (order_id, status, note) VALUES (?, ?, ?)", orderID, newStatus, note)
	return err
}


// ===========================================================================
// HTML TEMPLATES (embedded)
// ===========================================================================

func (app *App) renderHTML(w http.ResponseWriter, tmpl string, data interface{}) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, tmpl)
}

func (app *App) renderPage(w http.ResponseWriter, r *http.Request, title, body string) {
	pd := app.newPageData(w, r, title)
	flash := ""
	if pd.Flash != "" {
		flash = fmt.Sprintf(`<div class="alert alert-%s">%s</div>`, pd.FlashType, pd.Flash)
	}
	cartBadge := `<span class="count" style="display:none">0</span>`
	if pd.CartCount > 0 {
		cartBadge = fmt.Sprintf(`<span class="count">%d</span>`, pd.CartCount)
	}
	userNav := `<a href="/login">Login</a><a href="/register">Register</a>`
	if pd.User != nil {
		userNav = fmt.Sprintf(`<a href="/account">%s</a><a href="/logout">Logout</a>`, pd.User.Name)
		if pd.User.Role == "admin" {
			userNav = fmt.Sprintf(`<a href="/admin">Admin</a>%s`, userNav)
		}
	}
	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="csrf-token" content="%s">
<title>%s - %s</title>
<link rel="stylesheet" href="/static/style.css">
</head>
<body>
<header class="site-header">
<div class="header-card">
<a href="/" class="header-logo"><img src="/static/logo.svg" alt="%s"><span>%s</span></a>
<nav class="header-nav">
<a href="/catalog">Shop</a>
<a href="/cart" class="cart-badge">Cart %s</a>
%s
</nav>
</div>
</header>
<main class="container">
%s
%s
</main>
<footer class="site-footer">
<p>&copy; %d %s &middot; Family-owned nursery in Missouri &middot; <a href="/page/shipping-policy">Shipping</a> &middot; <a href="/page/returns-policy">Returns</a> &middot; <a href="/page/faq">FAQ</a></p>
</footer>
<script src="/static/app.js"></script>
</body>
</html>`, pd.CSRFToken, title, app.Config.StoreName, app.Config.StoreName, app.Config.StoreName, cartBadge, userNav, flash, body, time.Now().Year(), app.Config.StoreName)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(html))
}

// ===========================================================================
// PUBLIC HANDLERS
// ===========================================================================

func (app *App) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	heroTitle := app.getContentBlock("hero_title")
	if heroTitle == "" {
		heroTitle = "Grow Missouri Native"
	}
	heroSubtitle := app.getContentBlock("hero_subtitle")
	if heroSubtitle == "" {
		heroSubtitle = "Sustainably grown native seedlings for prairies, gardens, and restoration projects."
	}
	trustMsg := app.getContentBlock("trust_message")
	if trustMsg == "" {
		trustMsg = "Family-owned since 2010 &middot; 5,000+ happy customers &middot; Grown in Missouri soil"
	}

	natives, _ := app.getProducts("native", "", "", "", "")
	spotlight := natives
	if len(spotlight) > 4 {
		spotlight = spotlight[:4]
	}

	body := fmt.Sprintf(`
<section class="hero">
<h1>%s</h1>
<p>%s</p>
<a href="/catalog" class="btn btn-primary">Browse Native Seedlings</a>
</section>
<div class="trust-bar">%s</div>
<h2 class="section-title">Native Spotlight</h2>
<div class="product-grid">`, heroTitle, heroSubtitle, trustMsg)

	for _, p := range spotlight {
		badge := `<span class="badge badge-native">Native</span>`
		stockClass := "stock-ok"
		stockText := fmt.Sprintf("In Stock (%d)", p.Stock)
		if p.Stock <= 5 && p.Stock > 0 {
			stockClass = "stock-low"
			stockText = fmt.Sprintf("Low Stock (%d left)", p.Stock)
		} else if p.Stock == 0 {
			stockClass = "stock-out"
			stockText = "Out of Stock"
		}
		body += fmt.Sprintf(`
<div class="product-card">
<a href="/product/%s"><img src="%s" alt="%s" loading="lazy"></a>
<div class="info">
%s
<h3><a href="/product/%s">%s</a></h3>
<p class="price">%s</p>
<p class="meta %s">%s</p>
<button class="btn btn-primary btn-small" data-add-to-cart="%d">Add to Cart</button>
</div>
</div>`, p.Slug, p.ImagePath, p.Name, badge, p.Slug, p.Name, p.PriceFormatted(), stockClass, stockText, p.ID)
	}
	body += `</div>
<div class="mt-3 text-center"><a href="/catalog" class="btn btn-secondary">View Full Catalog</a></div>`

	app.renderPage(w, r, "Home", body)
}

func (app *App) handleCatalog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	native := q.Get("type")
	sunlight := q.Get("sunlight")
	water := q.Get("water")
	bloom := q.Get("bloom")
	search := q.Get("q")

	products, _ := app.getProducts(native, sunlight, water, bloom, search)

	sel := func(current, val string) string {
		if current == val {
			return " selected"
		}
		return ""
	}

	body := fmt.Sprintf(`<h1 class="section-title">Seedling Catalog</h1>
<form id="catalog-filters" class="filters" method="GET" action="/catalog">
<input type="search" name="q" placeholder="Search seedlings..." value="%s">
<select name="type"><option value="">All Types</option><option value="native"%s>Native Only</option><option value="nonnative"%s>Non-Native</option></select>
<select name="sunlight"><option value="">Any Sunlight</option><option value="full"%s>Full Sun</option><option value="partial"%s>Partial Shade</option><option value="shade"%s>Shade</option></select>
<select name="water"><option value="">Any Water Needs</option><option value="low"%s>Low</option><option value="moderate"%s>Moderate</option><option value="high"%s>High</option></select>
<select name="bloom"><option value="">Any Bloom Season</option><option value="spring"%s>Spring</option><option value="summer"%s>Summer</option><option value="fall"%s>Fall</option></select>
</form>
<p class="text-muted mb-2">%d seedlings found</p>
<div class="product-grid">`,
		search,
		sel(native, "native"), sel(native, "nonnative"),
		sel(sunlight, "full"), sel(sunlight, "partial"), sel(sunlight, "shade"),
		sel(water, "low"), sel(water, "moderate"), sel(water, "high"),
		sel(bloom, "spring"), sel(bloom, "summer"), sel(bloom, "fall"),
		len(products))

	for _, p := range products {
		badge := `<span class="badge badge-native">Native</span>`
		if !p.IsNative {
			badge = `<span class="badge badge-nonnative">Non-Native</span>`
		}
		stockClass := "stock-ok"
		stockText := "In Stock"
		if p.Stock <= 5 && p.Stock > 0 {
			stockClass = "stock-low"
			stockText = fmt.Sprintf("Only %d left", p.Stock)
		} else if p.Stock == 0 {
			stockClass = "stock-out"
			stockText = "Out of Stock"
		}
		addBtn := fmt.Sprintf(`<button class="btn btn-primary btn-small" data-add-to-cart="%d">Add to Cart</button>`, p.ID)
		if p.Stock == 0 {
			addBtn = `<span class="btn btn-small" style="opacity:0.5;cursor:default">Sold Out</span>`
		}
		body += fmt.Sprintf(`
<div class="product-card">
<a href="/product/%s"><img src="%s" alt="%s" loading="lazy"></a>
<div class="info">
%s
<h3><a href="/product/%s">%s</a></h3>
<p class="price">%s</p>
<p class="meta %s">%s</p>
%s
</div>
</div>`, p.Slug, p.ImagePath, p.Name, badge, p.Slug, p.Name, p.PriceFormatted(), stockClass, stockText, addBtn)
	}
	body += `</div>`
	app.renderPage(w, r, "Catalog", body)
}

func (app *App) handleProduct(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimPrefix(r.URL.Path, "/product/")
	if slug == "" {
		http.NotFound(w, r)
		return
	}
	p, err := app.getProductBySlug(slug)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	badge := `<span class="badge badge-native">Missouri Native</span>`
	if !p.IsNative {
		badge = `<span class="badge badge-nonnative">Non-Native (grows in Missouri)</span>`
	}
	stockHTML := fmt.Sprintf(`<span class="stock-ok">In Stock (%d available)</span>`, p.Stock)
	if p.Stock <= 5 && p.Stock > 0 {
		stockHTML = fmt.Sprintf(`<span class="stock-low">Low Stock - Only %d remaining</span>`, p.Stock)
	} else if p.Stock == 0 {
		stockHTML = `<span class="stock-out">Currently Out of Stock</span>`
	}
	addBtn := fmt.Sprintf(`<button class="btn btn-primary" data-add-to-cart="%d">Add to Cart</button>`, p.ID)
	if p.Stock == 0 {
		addBtn = `<button class="btn btn-primary" disabled style="opacity:0.5">Out of Stock</button>`
	}

	body := fmt.Sprintf(`
<div class="product-detail">
<div class="gallery"><img src="%s" alt="%s"></div>
<div class="details">
%s
<h1>%s</h1>
<p class="price">%s</p>
<p>%s</p>
<p class="mt-2">%s</p>
%s
<dl class="care-info">
<dt>Sunlight</dt><dd>%s</dd>
<dt>Water Needs</dt><dd>%s</dd>
<dt>Bloom Season</dt><dd>%s</dd>
<dt>Height</dt><dd>%s</dd>
<dt>Care Notes</dt><dd>%s</dd>
</dl>
</div>
</div>`, p.ImagePath, p.Name, badge, p.Name, p.PriceFormatted(), p.Description, stockHTML, addBtn,
		strings.Title(p.Sunlight), strings.Title(p.WaterNeeds), strings.Title(p.BloomSeason), p.Height, p.CareNotes)

	app.renderPage(w, r, p.Name, body)
}

func (app *App) handleCart(w http.ResponseWriter, r *http.Request) {
	cart := app.getCartWithItems(r, w)

	if cart == nil || len(cart.Items) == 0 {
		app.renderPage(w, r, "Cart", `<h1 class="section-title">Your Cart</h1><p>Your cart is empty. <a href="/catalog">Browse our seedlings</a></p>`)
		return
	}

	body := `<h1 class="section-title">Your Cart</h1><div class="table-wrap"><table class="cart-table"><thead><tr><th></th><th>Product</th><th>Price</th><th>Qty</th><th>Total</th><th></th></tr></thead><tbody>`
	for _, item := range cart.Items {
		lineTotal := formatCents(item.PriceCents * int64(item.Quantity))
		stockWarn := ""
		if item.Quantity > item.Stock {
			stockWarn = fmt.Sprintf(` <span class="badge badge-low-stock">Only %d available</span>`, item.Stock)
		}
		body += fmt.Sprintf(`<tr>
<td><img src="%s" alt="%s"></td>
<td><a href="/product/%s">%s</a>%s</td>
<td>%s</td>
<td>
<div class="qty-control">
<form method="POST" action="/cart/update"><input type="hidden" name="csrf_token" value="%s"><input type="hidden" name="item_id" value="%d"><input type="hidden" name="qty" value="%d"><button type="submit" class="qty-btn">-</button></form>
<span>%d</span>
<form method="POST" action="/cart/update"><input type="hidden" name="csrf_token" value="%s"><input type="hidden" name="item_id" value="%d"><input type="hidden" name="qty" value="%d"><button type="submit" class="qty-btn">+</button></form>
</div>
</td>
<td><strong>%s</strong></td>
<td><form method="POST" action="/cart/remove"><input type="hidden" name="csrf_token" value="%s"><input type="hidden" name="item_id" value="%d"><button type="submit" class="btn btn-danger btn-small">Remove</button></form></td>
</tr>`,
			item.ImagePath, item.ProductName, item.Slug, item.ProductName, stockWarn,
			formatCents(item.PriceCents),
			app.generateCSRFToken(), item.ID, item.Quantity-1,
			item.Quantity,
			app.generateCSRFToken(), item.ID, item.Quantity+1,
			lineTotal,
			app.generateCSRFToken(), item.ID)
	}
	body += fmt.Sprintf(`</tbody></table></div>
<div class="cart-summary">
<p class="total">Subtotal: %s</p>
<p class="text-muted mt-1">Shipping calculated at checkout</p>
<a href="/checkout" class="btn btn-primary mt-2">Proceed to Checkout</a>
</div>`, cart.TotalFormatted())

	app.renderPage(w, r, "Cart", body)
}

func (app *App) handleCartAdd(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	productID, _ := strconv.ParseInt(r.FormValue("product_id"), 10, 64)
	qty, _ := strconv.Atoi(r.FormValue("qty"))
	if qty < 1 {
		qty = 1
	}

	p, err := app.getProductByID(productID)
	if err != nil || p == nil {
		http.Error(w, "Product not found", http.StatusNotFound)
		return
	}
	if p.Stock < qty {
		http.Error(w, "Insufficient stock", http.StatusBadRequest)
		return
	}

	cart := app.getOrCreateCart(r, w)
	if cart == nil {
		http.Error(w, "Could not create cart", http.StatusInternalServerError)
		return
	}

	var existingQty int
	err = app.DB.QueryRow("SELECT quantity FROM cart_items WHERE cart_id = ? AND product_id = ?", cart.ID, productID).Scan(&existingQty)
	if err == nil {
		newQty := existingQty + qty
		if newQty > p.Stock {
			newQty = p.Stock
		}
		app.DB.Exec("UPDATE cart_items SET quantity = ? WHERE cart_id = ? AND product_id = ?", newQty, cart.ID, productID)
	} else {
		app.DB.Exec("INSERT INTO cart_items (cart_id, product_id, quantity) VALUES (?, ?, ?)", cart.ID, productID, qty)
	}
	app.DB.Exec("UPDATE carts SET updated_at = ? WHERE id = ?", time.Now(), cart.ID)

	if r.Header.Get("Accept") == "application/json" || r.Header.Get("X-Requested-With") != "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	app.setFlash(w, "Added to cart!", "success")
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

func (app *App) handleCartUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	itemID, _ := strconv.ParseInt(r.FormValue("item_id"), 10, 64)
	qty, _ := strconv.Atoi(r.FormValue("qty"))

	if qty <= 0 {
		app.DB.Exec("DELETE FROM cart_items WHERE id = ?", itemID)
	} else {
		app.DB.Exec("UPDATE cart_items SET quantity = ? WHERE id = ?", qty, itemID)
	}
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

func (app *App) handleCartRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	itemID, _ := strconv.ParseInt(r.FormValue("item_id"), 10, 64)
	app.DB.Exec("DELETE FROM cart_items WHERE id = ?", itemID)
	http.Redirect(w, r, "/cart", http.StatusSeeOther)
}

func (app *App) handleCartCount(w http.ResponseWriter, r *http.Request) {
	count := app.getCartItemCount(r)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int{"count": count})
}

// ===========================================================================
// CHECKOUT HANDLERS
// ===========================================================================

func (app *App) handleCheckout(w http.ResponseWriter, r *http.Request) {
	cart := app.getCartWithItems(r, w)
	if cart == nil || len(cart.Items) == 0 {
		app.setFlash(w, "Your cart is empty", "error")
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}
	user := app.getCurrentUser(r)
	emailVal := ""
	nameVal := ""
	addressVal := ""
	cityVal := ""
	stateVal := ""
	zipVal := ""
	if user != nil {
		emailVal = user.Email
		nameVal = user.Name
		addressVal = user.ShippingAddress
		cityVal = user.ShippingCity
		stateVal = user.ShippingState
		zipVal = user.ShippingZip
	}

	csrf := app.generateCSRFToken()
	body := fmt.Sprintf(`<h1 class="section-title">Checkout</h1>
<div class="card">
<form method="POST" action="/checkout/process">
<input type="hidden" name="csrf_token" value="%s">
<h2>Contact Information</h2>
<div class="form-group"><label>Email</label><input type="email" name="email" value="%s" required></div>
<h2 class="mt-3">Shipping Address</h2>
<div class="form-row">
<div class="form-group"><label>Full Name</label><input type="text" name="name" value="%s" required></div>
</div>
<div class="form-group"><label>Address</label><input type="text" name="address" value="%s" required></div>
<div class="form-row">
<div class="form-group"><label>City</label><input type="text" name="city" value="%s" required></div>
<div class="form-group"><label>State</label><input type="text" name="state" maxlength="2" placeholder="MO" value="%s" required></div>
</div>
<div class="form-group"><label>ZIP Code</label><input type="text" name="zip" maxlength="10" value="%s" required></div>
<h2 class="mt-3">Order Summary</h2>`, csrf, emailVal, nameVal, addressVal, cityVal, stateVal, zipVal)

	for _, item := range cart.Items {
		body += fmt.Sprintf(`<p>%s x%d - %s</p>`, item.ProductName, item.Quantity, formatCents(item.PriceCents*int64(item.Quantity)))
	}
	subtotal := cart.TotalCents()
	shipping := app.calculateShipping(subtotal)
	tax := calculateTax(subtotal, app.Config.TaxRate)
	total := subtotal + shipping + tax
	shippingText := formatCents(shipping)
	if shipping == 0 {
		shippingText = "FREE"
	}

	body += fmt.Sprintf(`
<hr style="border:0;border-top:1px solid var(--line);margin:16px 0">
<p>Subtotal: %s</p>
<p>Shipping: %s</p>
<p>Tax: %s</p>
<p><strong>Total: %s</strong></p>`, formatCents(subtotal), shippingText, formatCents(tax), formatCents(total))

	if user == nil {
		body += `
<div class="card mt-3" style="background:var(--bg-alt,#f8f8f5);border:1px solid var(--line)">
<h3>Create an account?</h3>
<p class="text-muted">Save your shipping address for faster checkout next time, track your order history, and get notified when your plants ship.</p>
<div class="form-group"><label>Password (min 8 characters)</label><input type="password" name="register_password" minlength="8" placeholder="Leave blank to checkout as guest"></div>
</div>`
	}

	body += `
<button type="submit" class="btn btn-primary mt-2">Pay with Stripe</button>
</form>
</div>`

	app.renderPage(w, r, "Checkout", body)
}

func (app *App) handleCheckoutProcess(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Redirect(w, r, "/checkout", http.StatusSeeOther)
		return
	}

	email := sanitizeInput(r.FormValue("email"))
	name := sanitizeInput(r.FormValue("name"))
	address := sanitizeInput(r.FormValue("address"))
	city := sanitizeInput(r.FormValue("city"))
	state := strings.ToUpper(sanitizeInput(r.FormValue("state")))
	zip := sanitizeInput(r.FormValue("zip"))

	if !isValidEmail(email) || name == "" || address == "" || city == "" {
		app.setFlash(w, "Please fill in all required fields correctly", "error")
		http.Redirect(w, r, "/checkout", http.StatusSeeOther)
		return
	}
	if !validStates[state] {
		app.setFlash(w, "Please enter a valid US state abbreviation", "error")
		http.Redirect(w, r, "/checkout", http.StatusSeeOther)
		return
	}
	if !isValidZip(zip) {
		app.setFlash(w, "Please enter a valid ZIP code", "error")
		http.Redirect(w, r, "/checkout", http.StatusSeeOther)
		return
	}

	cart := app.getCartWithItems(r, w)
	if cart == nil || len(cart.Items) == 0 {
		app.setFlash(w, "Your cart is empty", "error")
		http.Redirect(w, r, "/cart", http.StatusSeeOther)
		return
	}

	for _, item := range cart.Items {
		if item.Quantity > item.Stock {
			app.setFlash(w, fmt.Sprintf("%s only has %d in stock", item.ProductName, item.Stock), "error")
			http.Redirect(w, r, "/cart", http.StatusSeeOther)
			return
		}
	}

	subtotal := cart.TotalCents()
	shipping := app.calculateShipping(subtotal)
	tax := calculateTax(subtotal, app.Config.TaxRate)
	total := subtotal + shipping + tax
	orderNumber := generateOrderNumber()

	user := app.getCurrentUser(r)

	// Register account if guest provided a password
	registerPassword := r.FormValue("register_password")
	if user == nil && len(registerPassword) >= 8 {
		var existingID int64
		app.DB.QueryRow("SELECT id FROM users WHERE email = ?", email).Scan(&existingID)
		if existingID == 0 {
			salt := generateRandomString(16)
			hash := hashPassword(registerPassword, salt)
			res, err := app.DB.Exec(`INSERT INTO users (email, password_hash, salt, name, role, email_verified, shipping_address, shipping_city, shipping_state, shipping_zip)
				VALUES (?, ?, ?, ?, 'customer', 1, ?, ?, ?, ?)`,
				email, hash, salt, name, address, city, state, zip)
			if err == nil {
				newUserID, _ := res.LastInsertId()
				user = &User{ID: newUserID, Email: email, Name: name}
				sessToken, err := app.createSession(newUserID)
				if err == nil {
					app.setSessionCookie(w, sessToken)
				}
			}
		}
	}

	var userID sql.NullInt64
	if user != nil {
		userID = sql.NullInt64{Int64: user.ID, Valid: true}
		app.DB.Exec(`UPDATE users SET shipping_address = ?, shipping_city = ?, shipping_state = ?, shipping_zip = ? WHERE id = ?`,
			address, city, state, zip, user.ID)
	}

	guestToken := generateRandomString(32)

	res, err := app.DB.Exec(`
		INSERT INTO orders (user_id, email, order_number, status, subtotal_cents, shipping_cents, tax_cents, total_cents,
			shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip, guest_token)
		VALUES (?, ?, ?, 'new', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, email, orderNumber, subtotal, shipping, tax, total, name, address, city, state, zip, guestToken)
	if err != nil {
		log.Printf("Error creating order: %v", err)
		app.setFlash(w, "Error creating order", "error")
		http.Redirect(w, r, "/checkout", http.StatusSeeOther)
		return
	}
	orderID, _ := res.LastInsertId()

	for _, item := range cart.Items {
		app.DB.Exec("INSERT INTO order_items (order_id, product_id, product_name, price_cents, quantity) VALUES (?, ?, ?, ?, ?)",
			orderID, item.ProductID, item.ProductName, item.PriceCents, item.Quantity)
	}

	app.DB.Exec("INSERT INTO order_status_events (order_id, status, note) VALUES (?, 'new', 'Order created')", orderID)

	if user == nil {
		app.DB.Exec("INSERT INTO guest_order_access_tokens (order_id, token, email, expires_at) VALUES (?, ?, ?, ?)",
			orderID, guestToken, email, time.Now().Add(90*24*time.Hour))
	}

	order, _ := app.getOrderByID(orderID)
	stripeSession, err := app.CreateStripeCheckoutSession(order, order.Items)
	if err != nil {
		log.Printf("Stripe error: %v", err)
		app.setFlash(w, "Payment system error. Please try again.", "error")
		http.Redirect(w, r, "/checkout", http.StatusSeeOther)
		return
	}

	app.DB.Exec("UPDATE orders SET stripe_session_id = ? WHERE id = ?", stripeSession.ID, orderID)

	http.Redirect(w, r, stripeSession.URL, http.StatusSeeOther)
}

func (app *App) handleOrderSuccess(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("session_id")
	if sessionID == "" {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	var orderNumber, guestToken string
	err := app.DB.QueryRow("SELECT order_number, guest_token FROM orders WHERE stripe_session_id = ?", sessionID).
		Scan(&orderNumber, &guestToken)
	if err != nil {
		app.setFlash(w, "Order not found", "error")
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	user := app.getCurrentUser(r)
	trackLink := fmt.Sprintf("/track?order=%s&token=%s", orderNumber, guestToken)
	if user != nil {
		trackLink = "/account/orders"
	}

	app.DB.Exec("DELETE FROM cart_items WHERE cart_id IN (SELECT id FROM carts WHERE session_token = ? OR user_id = ?)",
		app.getCartToken(r), func() interface{} { if user != nil { return user.ID }; return -1 }())

	body := fmt.Sprintf(`
<div class="card text-center">
<h1 style="color:var(--accent)">Order Confirmed!</h1>
<p class="mt-2">Thank you for your order. Your order number is:</p>
<p style="font-size:var(--text-lg);font-weight:700">%s</p>
<p class="text-muted mt-2">You will receive a confirmation email shortly.</p>
<a href="%s" class="btn btn-primary mt-3">Track Your Order</a>
<a href="/catalog" class="btn btn-secondary mt-2">Continue Shopping</a>
</div>`, orderNumber, trackLink)

	app.renderPage(w, r, "Order Confirmed", body)
}

func (app *App) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 65536))
	if err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	sig := r.Header.Get("Stripe-Signature")
	stripeEvent, verifyErr := app.VerifyStripeWebhookSignature(body, sig)
	if verifyErr != nil {
		http.Error(w, "Invalid signature", http.StatusForbidden)
		return
	}

	_ = stripeEvent
	var event map[string]interface{}
	if err := json.Unmarshal(body, &event); err != nil {
		http.Error(w, "Bad JSON", http.StatusBadRequest)
		return
	}

	eventType, _ := event["type"].(string)
	if eventType != "checkout.session.completed" {
		w.WriteHeader(http.StatusOK)
		return
	}

	data, _ := event["data"].(map[string]interface{})
	obj, _ := data["object"].(map[string]interface{})
	sessionID, _ := obj["id"].(string)
	paymentIntent, _ := obj["payment_intent"].(string)

	var orderID int64
	var currentStatus string
	err = app.DB.QueryRow("SELECT id, status FROM orders WHERE stripe_session_id = ?", sessionID).Scan(&orderID, &currentStatus)
	if err != nil {
		log.Printf("Webhook: order not found for session %s", sessionID)
		w.WriteHeader(http.StatusOK)
		return
	}

	if currentStatus != "new" {
		w.WriteHeader(http.StatusOK)
		return
	}

	app.DB.Exec("UPDATE orders SET stripe_payment_id = ?, updated_at = ? WHERE id = ?", paymentIntent, time.Now(), orderID)
	app.DB.Exec("INSERT INTO payments (order_id, stripe_session_id, stripe_payment_id, amount_cents, status) SELECT id, stripe_session_id, ?, total_cents, 'succeeded' FROM orders WHERE id = ?", paymentIntent, orderID)

	order, err := app.getOrderByID(orderID)
	if err != nil {
		log.Printf("Webhook: cannot load order %d: %v", orderID, err)
		w.WriteHeader(http.StatusOK)
		return
	}

	allStocked := true
	for _, item := range order.Items {
		if err := app.reserveStock(item.ProductID, item.Quantity, orderID); err != nil {
			log.Printf("Webhook: stock reservation failed for product %d: %v", item.ProductID, err)
			allStocked = false
		}
	}

	if !allStocked {
		app.DB.Exec("INSERT INTO order_status_events (order_id, status, note) VALUES (?, 'new', 'Stock reservation partially failed - manual review needed')", orderID)
	}

	app.DB.Exec("DELETE FROM cart_items WHERE cart_id IN (SELECT c.id FROM carts c JOIN orders o ON (c.user_id = o.user_id OR c.session_token != '') WHERE o.id = ?)", orderID)

	go app.SendOrderConfirmation(order)

	w.WriteHeader(http.StatusOK)
}

// ===========================================================================
// AUTH HANDLERS
// ===========================================================================

func (app *App) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		csrf := app.generateCSRFToken()
		body := fmt.Sprintf(`<div class="card" style="max-width:440px;margin:0 auto">
<h1>Log In</h1>
<form method="POST" action="/login">
<input type="hidden" name="csrf_token" value="%s">
<input type="hidden" name="next" value="%s">
<div class="form-group"><label>Email</label><input type="email" name="email" required></div>
<div class="form-group"><label>Password</label><input type="password" name="password" required></div>
<button type="submit" class="btn btn-primary" style="width:100%%">Log In</button>
</form>
<p class="mt-2 text-center text-muted">Don't have an account? <a href="/register">Register</a></p>
</div>`, csrf, r.URL.Query().Get("next"))
		app.renderPage(w, r, "Login", body)
		return
	}

	email := sanitizeInput(r.FormValue("email"))
	password := r.FormValue("password")
	next := r.FormValue("next")

	var user User
	err := app.DB.QueryRow("SELECT id, email, password_hash, salt, name, role, email_verified, shipping_address, shipping_city, shipping_state, shipping_zip FROM users WHERE email = ?", email).
		Scan(&user.ID, &user.Email, &user.PasswordHash, &user.Salt, &user.Name, &user.Role, &user.EmailVerified, &user.ShippingAddress, &user.ShippingCity, &user.ShippingState, &user.ShippingZip)
	if err != nil || !verifyPassword(password, user.Salt, user.PasswordHash) {
		app.setFlash(w, "Invalid email or password", "error")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	if !user.EmailVerified {
		app.setFlash(w, "Please verify your email before logging in. Check your inbox.", "error")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	sessToken, err := app.createSession(user.ID)
	if err != nil {
		app.setFlash(w, "Login error", "error")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	app.setSessionCookie(w, sessToken)
	app.mergeCartOnLogin(user.ID, r)

	if next != "" && strings.HasPrefix(next, "/") {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (app *App) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		csrf := app.generateCSRFToken()
		body := fmt.Sprintf(`<div class="card" style="max-width:440px;margin:0 auto">
<h1>Create Account</h1>
<form method="POST" action="/register">
<input type="hidden" name="csrf_token" value="%s">
<div class="form-group"><label>Name</label><input type="text" name="name" required></div>
<div class="form-group"><label>Email</label><input type="email" name="email" required></div>
<div class="form-group"><label>Password (min 8 characters)</label><input type="password" name="password" minlength="8" required></div>
<h2 class="mt-3">Shipping Address</h2>
<div class="form-group"><label>Address</label><input type="text" name="address" required></div>
<div class="form-row">
<div class="form-group"><label>City</label><input type="text" name="city" required></div>
<div class="form-group"><label>State</label><input type="text" name="state" maxlength="2" placeholder="MO" required></div>
</div>
<div class="form-group"><label>ZIP Code</label><input type="text" name="zip" maxlength="10" required></div>
<button type="submit" class="btn btn-primary" style="width:100%%">Create Account</button>
</form>
<p class="mt-2 text-center text-muted">Already have an account? <a href="/login">Log In</a></p>
</div>`, csrf)
		app.renderPage(w, r, "Register", body)
		return
	}

	name := sanitizeInput(r.FormValue("name"))
	email := sanitizeInput(r.FormValue("email"))
	password := r.FormValue("password")
	address := sanitizeInput(r.FormValue("address"))
	city := sanitizeInput(r.FormValue("city"))
	state := strings.ToUpper(sanitizeInput(r.FormValue("state")))
	zip := sanitizeInput(r.FormValue("zip"))

	if name == "" || !isValidEmail(email) || len(password) < 8 || address == "" || city == "" || state == "" || zip == "" {
		app.setFlash(w, "Please fill in all required fields (name, email, password, and shipping address)", "error")
		http.Redirect(w, r, "/register", http.StatusSeeOther)
		return
	}

	var existingID int64
	app.DB.QueryRow("SELECT id FROM users WHERE email = ?", email).Scan(&existingID)
	if existingID > 0 {
		app.setFlash(w, "An account with that email already exists", "error")
		http.Redirect(w, r, "/register", http.StatusSeeOther)
		return
	}

	salt := generateRandomString(16)
	hash := hashPassword(password, salt)
	res, err := app.DB.Exec(`INSERT INTO users (email, password_hash, salt, name, role, email_verified, shipping_address, shipping_city, shipping_state, shipping_zip)
		VALUES (?, ?, ?, ?, 'customer', 0, ?, ?, ?, ?)`,
		email, hash, salt, name, address, city, state, zip)
	if err != nil {
		app.setFlash(w, "Error creating account", "error")
		http.Redirect(w, r, "/register", http.StatusSeeOther)
		return
	}
	userID, _ := res.LastInsertId()

	token := generateRandomString(32)
	app.DB.Exec("INSERT INTO email_verification_tokens (user_id, token, expires_at) VALUES (?, ?, ?)",
		userID, token, time.Now().Add(24*time.Hour))

	go app.SendEmailVerification(email, token)

	app.setFlash(w, "Account created! Please check your email to verify your address.", "success")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (app *App) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		app.setFlash(w, "Invalid verification link", "error")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	var tokenID, userID int64
	var expiresAt time.Time
	var used bool
	err := app.DB.QueryRow("SELECT id, user_id, expires_at, used FROM email_verification_tokens WHERE token = ?", token).
		Scan(&tokenID, &userID, &expiresAt, &used)
	if err != nil {
		app.setFlash(w, "Invalid verification link", "error")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if used {
		app.setFlash(w, "This link has already been used", "info")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if time.Now().After(expiresAt) {
		app.setFlash(w, "This verification link has expired. Please register again.", "error")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	app.DB.Exec("UPDATE users SET email_verified = 1 WHERE id = ?", userID)
	app.DB.Exec("UPDATE email_verification_tokens SET used = 1 WHERE id = ?", tokenID)

	app.setFlash(w, "Email verified! You can now log in.", "success")
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (app *App) handleLogout(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(sessionCookieName)
	if err == nil {
		app.destroySession(c.Value)
	}
	app.clearSessionCookie(w)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ===========================================================================
// ACCOUNT HANDLERS
// ===========================================================================

func (app *App) handleAccount(w http.ResponseWriter, r *http.Request) {
	user := app.getCurrentUser(r)
	orders, _ := app.getUserOrders(user.ID)

	csrf := app.generateCSRFToken()
	addressDisplay := "No address saved"
	if user.ShippingAddress != "" {
		addressDisplay = fmt.Sprintf("%s<br>%s, %s %s", user.ShippingAddress, user.ShippingCity, user.ShippingState, user.ShippingZip)
	}

	body := fmt.Sprintf(`<h1 class="section-title">My Account</h1>
<div class="card mb-3">
<h2>Profile</h2>
<p><strong>Name:</strong> %s</p>
<p><strong>Email:</strong> %s</p>
</div>
<div class="card mb-3">
<h2>Shipping Address</h2>
<p>%s</p>
<details><summary class="btn btn-secondary btn-small">Edit Address</summary>
<form method="POST" action="/account/address" class="mt-2">
<input type="hidden" name="csrf_token" value="%s">
<div class="form-group"><label>Address</label><input type="text" name="address" value="%s" required></div>
<div class="form-row">
<div class="form-group"><label>City</label><input type="text" name="city" value="%s" required></div>
<div class="form-group"><label>State</label><input type="text" name="state" maxlength="2" value="%s" required></div>
</div>
<div class="form-group"><label>ZIP Code</label><input type="text" name="zip" maxlength="10" value="%s" required></div>
<button type="submit" class="btn btn-primary">Save Address</button>
</form>
</details>
</div>
<h2 class="section-title">Order History</h2>`, user.Name, user.Email, addressDisplay, csrf,
		user.ShippingAddress, user.ShippingCity, user.ShippingState, user.ShippingZip)

	if len(orders) == 0 {
		body += `<p class="text-muted">No orders yet. <a href="/catalog">Start shopping</a></p>`
	} else {
		body += `<div class="table-wrap"><table class="cart-table"><thead><tr><th>Order</th><th>Date</th><th>Status</th><th>Total</th><th></th></tr></thead><tbody>`
		for _, o := range orders {
			body += fmt.Sprintf(`<tr><td>%s</td><td>%s</td><td><span class="badge badge-native">%s</span></td><td>%s</td><td><a href="/account/order/%s" class="btn btn-secondary btn-small">View</a></td></tr>`,
				o.OrderNumber, o.CreatedAt.Format("Jan 2, 2006"), o.Status, o.TotalFormatted(), o.OrderNumber)
		}
		body += `</tbody></table></div>`
	}
	app.renderPage(w, r, "My Account", body)
}

func (app *App) handleAccountAddress(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	user := app.getCurrentUser(r)
	address := sanitizeInput(r.FormValue("address"))
	city := sanitizeInput(r.FormValue("city"))
	state := strings.ToUpper(sanitizeInput(r.FormValue("state")))
	zip := sanitizeInput(r.FormValue("zip"))

	if address == "" || city == "" || !validStates[state] || !isValidZip(zip) {
		app.setFlash(w, "Please fill in all address fields correctly", "error")
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}

	app.DB.Exec(`UPDATE users SET shipping_address = ?, shipping_city = ?, shipping_state = ?, shipping_zip = ? WHERE id = ?`,
		address, city, state, zip, user.ID)
	app.setFlash(w, "Shipping address updated", "success")
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

func (app *App) handleAccountOrder(w http.ResponseWriter, r *http.Request) {
	user := app.getCurrentUser(r)
	orderNum := strings.TrimPrefix(r.URL.Path, "/account/order/")
	order, err := app.getOrderByNumber(orderNum)
	if err != nil || !order.UserID.Valid || order.UserID.Int64 != user.ID {
		http.NotFound(w, r)
		return
	}
	app.renderOrderDetail(w, r, order)
}

func (app *App) renderOrderDetail(w http.ResponseWriter, r *http.Request, order *Order) {
	body := fmt.Sprintf(`<h1 class="section-title">Order %s</h1>
<div class="card mb-3">
<div class="flex-between"><span>Status: <strong>%s</strong></span><span>Placed: %s</span></div>
<hr style="border:0;border-top:1px solid var(--line);margin:12px 0">
<h3>Items</h3>`, order.OrderNumber, order.Status, order.CreatedAt.Format("Jan 2, 2006 3:04 PM"))

	for _, item := range order.Items {
		body += fmt.Sprintf(`<p>%s x%d — %s</p>`, item.ProductName, item.Quantity, formatCents(item.LineTotal()))
	}
	shippingText := formatCents(order.ShippingCents)
	if order.ShippingCents == 0 {
		shippingText = "FREE"
	}
	body += fmt.Sprintf(`
<hr style="border:0;border-top:1px solid var(--line);margin:12px 0">
<p>Subtotal: %s</p>
<p>Shipping: %s</p>
<p>Tax: %s</p>
<p><strong>Total: %s</strong></p>
</div>
<div class="card mb-3">
<h3>Shipping Address</h3>
<p>%s<br>%s<br>%s, %s %s</p>
</div>
<div class="card">
<h3>Order Timeline</h3>
<div class="timeline">`, order.SubtotalFormatted(), shippingText, formatCents(order.TaxCents), order.TotalFormatted(),
		order.ShippingName, order.ShippingAddress, order.ShippingCity, order.ShippingState, order.ShippingZip)

	for _, ev := range order.StatusEvents {
		body += fmt.Sprintf(`<div class="timeline-item"><span class="status">%s</span><span class="time"> — %s</span><p class="text-muted">%s</p></div>`,
			ev.Status, ev.CreatedAt.Format("Jan 2, 3:04 PM"), ev.Note)
	}
	body += `</div></div>`
	app.renderPage(w, r, "Order "+order.OrderNumber, body)
}

// ===========================================================================
// GUEST ORDER TRACKING
// ===========================================================================

func (app *App) handleTrack(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		orderNum := r.URL.Query().Get("order")
		token := r.URL.Query().Get("token")
		if orderNum != "" && token != "" {
			order, err := app.getOrderByNumber(orderNum)
			if err == nil && order.GuestToken == token {
				app.renderOrderDetail(w, r, order)
				return
			}
		}

		csrf := app.generateCSRFToken()
		body := fmt.Sprintf(`<div class="card" style="max-width:500px;margin:0 auto">
<h1>Track Your Order</h1>
<p class="text-muted mb-2">Enter your order number and the email used at checkout.</p>
<form method="POST" action="/track">
<input type="hidden" name="csrf_token" value="%s">
<div class="form-group"><label>Order Number</label><input type="text" name="order_number" placeholder="MNS-..." required></div>
<div class="form-group"><label>Email</label><input type="email" name="email" required></div>
<div class="form-group"><label>Tracking Token</label><input type="text" name="token" required></div>
<button type="submit" class="btn btn-primary" style="width:100%%">Look Up Order</button>
</form>
</div>`, csrf)
		app.renderPage(w, r, "Track Order", body)
		return
	}

	orderNum := sanitizeInput(r.FormValue("order_number"))
	email := sanitizeInput(r.FormValue("email"))
	token := sanitizeInput(r.FormValue("token"))

	var orderID int64
	var expiresAt time.Time
	err := app.DB.QueryRow(`
		SELECT g.order_id, g.expires_at FROM guest_order_access_tokens g
		JOIN orders o ON o.id = g.order_id
		WHERE o.order_number = ? AND g.email = ? AND g.token = ?`, orderNum, email, token).
		Scan(&orderID, &expiresAt)

	if err != nil || time.Now().After(expiresAt) {
		app.setFlash(w, "Order not found or tracking link expired", "error")
		http.Redirect(w, r, "/track", http.StatusSeeOther)
		return
	}

	order, err := app.getOrderByID(orderID)
	if err != nil {
		app.setFlash(w, "Order not found", "error")
		http.Redirect(w, r, "/track", http.StatusSeeOther)
		return
	}
	app.renderOrderDetail(w, r, order)
}

// ===========================================================================
// STATIC CONTENT PAGES
// ===========================================================================

func (app *App) handlePage(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/page/")
	key = strings.ReplaceAll(key, "-", "_")
	title := app.getContentBlockTitle(key)
	content := app.getContentBlock(key)
	if title == "" && content == "" {
		http.NotFound(w, r)
		return
	}
	formatted := formatContentHTML(content)
	body := fmt.Sprintf(`<div class="card"><h1>%s</h1><div class="mt-2">%s</div></div>`, title, formatted)
	app.renderPage(w, r, title, body)
}

func formatContentHTML(content string) string {
	paragraphs := strings.Split(content, "\n\n")
	var out strings.Builder
	for _, p := range paragraphs {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "Q:") {
			parts := strings.SplitN(p, "\n", 2)
			out.WriteString(`<div class="faq-item mb-2"><p><strong>`)
			out.WriteString(parts[0])
			out.WriteString(`</strong></p>`)
			if len(parts) > 1 {
				out.WriteString(`<p>`)
				out.WriteString(strings.TrimSpace(parts[1]))
				out.WriteString(`</p>`)
			}
			out.WriteString(`</div>`)
		} else {
			lines := strings.ReplaceAll(p, "\n", "<br>")
			out.WriteString(`<p>`)
			out.WriteString(lines)
			out.WriteString(`</p>`)
		}
	}
	return out.String()
}

// ===========================================================================
// ADMIN HANDLERS
// ===========================================================================

func (app *App) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	var ordersToday, lowStock, pendingOrders int
	var totalRevenue int64
	today := time.Now().Format("2006-01-02")
	app.DB.QueryRow("SELECT COUNT(*) FROM orders WHERE DATE(created_at) = ?", today).Scan(&ordersToday)
	app.DB.QueryRow("SELECT COUNT(*) FROM products WHERE stock <= 5 AND active = 1").Scan(&lowStock)
	app.DB.QueryRow("SELECT COUNT(*) FROM orders WHERE status IN ('new', 'fulfillment_in_progress')").Scan(&pendingOrders)
	app.DB.QueryRow("SELECT COALESCE(SUM(total_cents), 0) FROM orders WHERE status NOT IN ('cancelled')").Scan(&totalRevenue)

	body := fmt.Sprintf(`<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin" class="active">Dashboard</a>
<a href="/admin/products">Products</a>
<a href="/admin/orders">Orders</a>
<a href="/admin/content">Content</a>
</nav>
<div class="admin-content">
<h1 class="section-title">Dashboard</h1>
<div class="stat-grid">
<div class="stat-card"><div class="value">%d</div><div class="label">Orders Today</div></div>
<div class="stat-card"><div class="value">%d</div><div class="label">Low Stock Items</div></div>
<div class="stat-card"><div class="value">%d</div><div class="label">Pending Fulfillment</div></div>
<div class="stat-card"><div class="value">%s</div><div class="label">Total Revenue</div></div>
</div>
</div>
</div>`, ordersToday, lowStock, pendingOrders, formatCents(totalRevenue))

	app.renderPage(w, r, "Admin Dashboard", body)
}

func (app *App) handleAdminProducts(w http.ResponseWriter, r *http.Request) {
	rows, err := app.DB.Query("SELECT id, name, slug, description, price_cents, stock, image_path, is_native, sunlight, water_needs, bloom_season, height, care_notes, active, created_at FROM products ORDER BY name")
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var products []Product
	for rows.Next() {
		var p Product
		rows.Scan(&p.ID, &p.Name, &p.Slug, &p.Description, &p.PriceCents, &p.Stock, &p.ImagePath,
			&p.IsNative, &p.Sunlight, &p.WaterNeeds, &p.BloomSeason, &p.Height, &p.CareNotes, &p.Active, &p.CreatedAt)
		products = append(products, p)
	}

	body := `<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin">Dashboard</a>
<a href="/admin/products" class="active">Products</a>
<a href="/admin/orders">Orders</a>
<a href="/admin/content">Content</a>
</nav>
<div class="admin-content">
<div class="flex-between mb-3"><h1 class="section-title">Products</h1><a href="/admin/products/new" class="btn btn-primary">Add Product</a></div>
<div class="table-wrap"><table class="cart-table"><thead><tr><th>Image</th><th>Name</th><th>Price</th><th>Stock</th><th>Type</th><th>Status</th><th></th></tr></thead><tbody>`

	csrf := app.generateCSRFToken()
	for _, p := range products {
		typeBadge := `<span class="badge badge-native">Native</span>`
		if !p.IsNative {
			typeBadge = `<span class="badge badge-nonnative">Non-Native</span>`
		}
		statusBadge := `<span class="badge badge-native">Active</span>`
		toggleLabel := "Deactivate"
		if !p.Active {
			statusBadge = `<span class="badge badge-nonnative">Inactive</span>`
			toggleLabel = "Activate"
		}
		stockClass := ""
		if p.Stock <= 5 {
			stockClass = ` class="stock-low"`
		}
		body += fmt.Sprintf(`<tr><td><img src="%s" alt="" style="width:40px;height:40px;object-fit:cover;border-radius:4px"></td><td>%s</td><td>%s</td><td%s>%d</td><td>%s</td><td>%s</td><td style="white-space:nowrap">
<a href="/admin/products/edit/%d" class="btn btn-secondary btn-small">Edit</a>
<form method="POST" action="/admin/products/toggle" style="display:inline"><input type="hidden" name="csrf_token" value="%s"><input type="hidden" name="id" value="%d"><button type="submit" class="btn btn-secondary btn-small">%s</button></form>
<form method="POST" action="/admin/products/delete" style="display:inline" onsubmit="return confirm('Permanently delete this product?')"><input type="hidden" name="csrf_token" value="%s"><input type="hidden" name="id" value="%d"><button type="submit" class="btn btn-secondary btn-small" style="color:var(--danger,red)">Delete</button></form>
</td></tr>`,
			p.ImagePath, p.Name, p.PriceFormatted(), stockClass, p.Stock, typeBadge, statusBadge, p.ID, csrf, p.ID, toggleLabel, csrf, p.ID)
	}
	body += `</tbody></table></div></div></div>`
	app.renderPage(w, r, "Admin - Products", body)
}

func (app *App) handleAdminProductNew(w http.ResponseWriter, r *http.Request) {
	if r.Method == "GET" {
		app.renderProductForm(w, r, nil)
		return
	}
	app.saveProduct(w, r, 0)
}

func (app *App) handleAdminProductEdit(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/products/edit/")
	id, _ := strconv.ParseInt(idStr, 10, 64)
	if r.Method == "GET" {
		p, err := app.getProductByID(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		app.renderProductForm(w, r, p)
		return
	}
	app.saveProduct(w, r, id)
}

func (app *App) renderProductForm(w http.ResponseWriter, r *http.Request, p *Product) {
	title := "Add Product"
	action := "/admin/products/new"
	name, desc, price, stock, img := "", "", "", "0", ""
	sunlight, water, bloom, height, care := "full", "moderate", "", "", ""
	isNative, active := "1", "1"

	if p != nil {
		title = "Edit Product"
		action = fmt.Sprintf("/admin/products/edit/%d", p.ID)
		name = p.Name
		desc = p.Description
		price = fmt.Sprintf("%.2f", float64(p.PriceCents)/100)
		stock = fmt.Sprintf("%d", p.Stock)
		img = p.ImagePath
		sunlight = p.Sunlight
		water = p.WaterNeeds
		bloom = p.BloomSeason
		height = p.Height
		care = p.CareNotes
		if p.IsNative {
			isNative = "1"
		} else {
			isNative = "0"
		}
		if p.Active {
			active = "1"
		} else {
			active = "0"
		}
	}

	csrf := app.generateCSRFToken()
	selSun := func(v string) string { if sunlight == v { return " selected" }; return "" }
	selWat := func(v string) string { if water == v { return " selected" }; return "" }

	body := fmt.Sprintf(`<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin">Dashboard</a>
<a href="/admin/products" class="active">Products</a>
<a href="/admin/orders">Orders</a>
<a href="/admin/content">Content</a>
</nav>
<div class="admin-content">
<h1 class="section-title">%s</h1>
<div class="card">
<form method="POST" action="%s" enctype="multipart/form-data">
<input type="hidden" name="csrf_token" value="%s">
<div class="form-group"><label>Name</label><input type="text" name="name" value="%s" required></div>
<div class="form-group"><label>Description</label><textarea name="description" rows="4">%s</textarea></div>
<div class="form-row">
<div class="form-group"><label>Price ($)</label><input type="number" name="price" step="0.01" value="%s" required></div>
<div class="form-group"><label>Stock</label><input type="number" name="stock" value="%s" required></div>
</div>
<div class="form-row">
<div class="form-group"><label>Type</label><select name="is_native"><option value="1"%s>Native</option><option value="0"%s>Non-Native</option></select></div>
<div class="form-group"><label>Active</label><select name="active"><option value="1"%s>Active</option><option value="0"%s>Inactive</option></select></div>
</div>
<div class="form-row">
<div class="form-group"><label>Sunlight</label><select name="sunlight"><option value="full"%s>Full Sun</option><option value="partial"%s>Partial Shade</option><option value="shade"%s>Shade</option></select></div>
<div class="form-group"><label>Water Needs</label><select name="water_needs"><option value="low"%s>Low</option><option value="moderate"%s>Moderate</option><option value="high"%s>High</option></select></div>
</div>
<div class="form-row">
<div class="form-group"><label>Bloom Season</label><input type="text" name="bloom_season" value="%s"></div>
<div class="form-group"><label>Height</label><input type="text" name="height" value="%s"></div>
</div>
<div class="form-group"><label>Care Notes</label><textarea name="care_notes" rows="3">%s</textarea></div>
<div class="form-group"><label>Product Image</label><input type="file" name="image" accept="image/*">`,
		title, action, csrf, name, desc, price, stock,
		func() string { if isNative == "1" { return " selected" }; return "" }(),
		func() string { if isNative == "0" { return " selected" }; return "" }(),
		func() string { if active == "1" { return " selected" }; return "" }(),
		func() string { if active == "0" { return " selected" }; return "" }(),
		selSun("full"), selSun("partial"), selSun("shade"),
		selWat("low"), selWat("moderate"), selWat("high"),
		bloom, height, care)

	if img != "" {
		body += fmt.Sprintf(`<p class="text-muted mt-1">Current image: <code>%s</code> (leave file empty to keep it)</p>
<img id="img-preview" src="%s" style="max-width:200px;margin-top:8px;border-radius:8px">`, img, img)
	} else {
		body += `<img id="img-preview" style="max-width:200px;margin-top:8px;border-radius:8px;display:none">`
	}

	body += `</div>
<button type="submit" class="btn btn-primary mt-2">Save Product</button>
</form>
</div></div></div>`

	app.renderPage(w, r, title, body)
}

func (app *App) saveProduct(w http.ResponseWriter, r *http.Request, id int64) {
	r.ParseMultipartForm(10 << 20)
	name := sanitizeInput(r.FormValue("name"))
	desc := sanitizeInput(r.FormValue("description"))
	priceStr := r.FormValue("price")
	stockStr := r.FormValue("stock")
	isNative := r.FormValue("is_native") == "1"
	active := r.FormValue("active") == "1"
	sunlight := r.FormValue("sunlight")
	waterNeeds := r.FormValue("water_needs")
	bloom := sanitizeInput(r.FormValue("bloom_season"))
	height := sanitizeInput(r.FormValue("height"))
	care := sanitizeInput(r.FormValue("care_notes"))

	priceF, _ := strconv.ParseFloat(priceStr, 64)
	priceCents := int64(priceF * 100)
	stock, _ := strconv.Atoi(stockStr)

	imagePath := ""
	file, header, err := r.FormFile("image")
	if err == nil {
		defer file.Close()
		ext := ".jpg"
		if strings.Contains(header.Filename, ".png") {
			ext = ".png"
		} else if strings.Contains(header.Filename, ".svg") {
			ext = ".svg"
		} else if strings.Contains(header.Filename, ".webp") {
			ext = ".webp"
		}
		fname := fmt.Sprintf("%s%s", slugify(name), ext)
		outPath := fmt.Sprintf("static/img/%s", fname)
		out, err := os.Create(outPath)
		if err == nil {
			io.Copy(out, file)
			out.Close()
			imagePath = "/static/img/" + fname
		}
	}

	slug := slugify(name)

	if id == 0 {
		if imagePath == "" {
			imagePath = "/static/img/purple-coneflower.svg"
		}
		_, err = app.DB.Exec(`INSERT INTO products (name, slug, description, price_cents, stock, image_path, is_native, sunlight, water_needs, bloom_season, height, care_notes, active)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			name, slug, desc, priceCents, stock, imagePath, isNative, sunlight, waterNeeds, bloom, height, care, active)
	} else {
		var oldImagePath string
		app.DB.QueryRow("SELECT image_path FROM products WHERE id = ?", id).Scan(&oldImagePath)
		if imagePath == "" {
			imagePath = oldImagePath
		} else if oldImagePath != "" && oldImagePath != imagePath {
			oldFile := strings.TrimPrefix(oldImagePath, "/")
			os.Remove(oldFile)
		}
		_, err = app.DB.Exec(`UPDATE products SET name=?, slug=?, description=?, price_cents=?, stock=?, image_path=?, is_native=?, sunlight=?, water_needs=?, bloom_season=?, height=?, care_notes=?, active=? WHERE id=?`,
			name, slug, desc, priceCents, stock, imagePath, isNative, sunlight, waterNeeds, bloom, height, care, active, id)
	}

	if err != nil {
		app.setFlash(w, "Error saving product: "+err.Error(), "error")
	} else {
		app.setFlash(w, "Product saved successfully", "success")
	}
	http.Redirect(w, r, "/admin/products", http.StatusSeeOther)
}

func (app *App) handleAdminProductToggle(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	app.DB.Exec("UPDATE products SET active = NOT active WHERE id = ?", id)
	app.setFlash(w, "Product status updated", "success")
	http.Redirect(w, r, "/admin/products", http.StatusSeeOther)
}

func (app *App) handleAdminProductDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)

	var imagePath string
	app.DB.QueryRow("SELECT image_path FROM products WHERE id = ?", id).Scan(&imagePath)

	_, err := app.DB.Exec("DELETE FROM products WHERE id = ?", id)
	if err != nil {
		app.setFlash(w, "Error deleting product: "+err.Error(), "error")
		http.Redirect(w, r, "/admin/products", http.StatusSeeOther)
		return
	}

	if imagePath != "" && imagePath != "/static/img/purple-coneflower.svg" {
		os.Remove(strings.TrimPrefix(imagePath, "/"))
	}

	app.setFlash(w, "Product deleted", "success")
	http.Redirect(w, r, "/admin/products", http.StatusSeeOther)
}

func (app *App) handleAdminOrders(w http.ResponseWriter, r *http.Request) {
	statusFilter := r.URL.Query().Get("status")
	query := "SELECT id, user_id, email, order_number, status, subtotal_cents, shipping_cents, tax_cents, total_cents, shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip, stripe_session_id, stripe_payment_id, guest_token, notes, created_at, updated_at FROM orders"
	var args []interface{}
	if statusFilter != "" {
		query += " WHERE status = ?"
		args = append(args, statusFilter)
	}
	query += " ORDER BY created_at DESC"

	rows, err := app.DB.Query(query, args...)
	if err != nil {
		http.Error(w, "Error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var orders []Order
	for rows.Next() {
		var o Order
		rows.Scan(&o.ID, &o.UserID, &o.Email, &o.OrderNumber, &o.Status, &o.SubtotalCents, &o.ShippingCents,
			&o.TaxCents, &o.TotalCents, &o.ShippingName, &o.ShippingAddress, &o.ShippingCity,
			&o.ShippingState, &o.ShippingZip, &o.StripeSessionID, &o.StripePaymentID, &o.GuestToken,
			&o.Notes, &o.CreatedAt, &o.UpdatedAt)
		orders = append(orders, o)
	}

	body := fmt.Sprintf(`<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin">Dashboard</a>
<a href="/admin/products">Products</a>
<a href="/admin/orders" class="active">Orders</a>
<a href="/admin/content">Content</a>
</nav>
<div class="admin-content">
<h1 class="section-title">Orders</h1>
<div class="filters mb-3">
<a href="/admin/orders" class="btn btn-secondary btn-small">All</a>
<a href="/admin/orders?status=new" class="btn btn-secondary btn-small">New</a>
<a href="/admin/orders?status=fulfillment_in_progress" class="btn btn-secondary btn-small">In Progress</a>
<a href="/admin/orders?status=fulfilled" class="btn btn-secondary btn-small">Fulfilled</a>
<a href="/admin/orders?status=shipped" class="btn btn-secondary btn-small">Shipped</a>
<a href="/admin/orders?status=completed" class="btn btn-secondary btn-small">Completed</a>
</div>
<div class="table-wrap"><table class="cart-table"><thead><tr><th>Order</th><th>Customer</th><th>Status</th><th>Total</th><th>Date</th><th></th></tr></thead><tbody>`)

	for _, o := range orders {
		body += fmt.Sprintf(`<tr><td>%s</td><td>%s</td><td><span class="badge badge-native">%s</span></td><td>%s</td><td>%s</td><td><a href="/admin/orders/%s" class="btn btn-secondary btn-small">View</a></td></tr>`,
			o.OrderNumber, o.Email, o.Status, o.TotalFormatted(), o.CreatedAt.Format("Jan 2"), o.OrderNumber)
	}
	body += `</tbody></table></div></div></div>`
	app.renderPage(w, r, "Admin - Orders", body)
}

func (app *App) handleAdminOrderDetail(w http.ResponseWriter, r *http.Request) {
	orderNum := strings.TrimPrefix(r.URL.Path, "/admin/orders/")
	if strings.Contains(orderNum, "/") {
		orderNum = strings.Split(orderNum, "/")[0]
	}
	order, err := app.getOrderByNumber(orderNum)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if r.Method == "POST" {
		newStatus := r.FormValue("status")
		note := sanitizeInput(r.FormValue("note"))
		if err := app.updateOrderStatus(order.ID, newStatus, note); err != nil {
			app.setFlash(w, "Error: "+err.Error(), "error")
		} else {
			app.setFlash(w, "Status updated to "+newStatus, "success")
			if newStatus == "shipped" || newStatus == "fulfilled" {
				go app.SendShippingNotification(order, newStatus)
			}
		}
		http.Redirect(w, r, "/admin/orders/"+orderNum, http.StatusSeeOther)
		return
	}

	csrf := app.generateCSRFToken()
	body := fmt.Sprintf(`<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin">Dashboard</a>
<a href="/admin/products">Products</a>
<a href="/admin/orders" class="active">Orders</a>
<a href="/admin/content">Content</a>
</nav>
<div class="admin-content">
<h1 class="section-title">Order %s</h1>
<div class="card mb-3">
<div class="flex-between"><span>Status: <strong>%s</strong></span><span>%s</span></div>
<p>Customer: %s (%s)</p>
<p>Payment: %s</p>
<h3 class="mt-2">Items</h3>`, order.OrderNumber, order.Status, order.CreatedAt.Format("Jan 2, 2006 3:04 PM"),
		order.ShippingName, order.Email, order.StripePaymentID)

	for _, item := range order.Items {
		body += fmt.Sprintf(`<p>%s x%d — %s</p>`, item.ProductName, item.Quantity, formatCents(item.LineTotal()))
	}
	body += fmt.Sprintf(`<p class="mt-2"><strong>Total: %s</strong></p>
<p>Ship to: %s, %s, %s %s</p>
</div>`, order.TotalFormatted(), order.ShippingAddress, order.ShippingCity, order.ShippingState, order.ShippingZip)

	nextStatuses := validTransitions[order.Status]
	if len(nextStatuses) > 0 {
		body += fmt.Sprintf(`<div class="card mb-3"><h3>Update Status</h3>
<form method="POST" action="/admin/orders/%s">
<input type="hidden" name="csrf_token" value="%s">
<div class="form-row">
<div class="form-group"><label>New Status</label><select name="status">`, order.OrderNumber, csrf)
		for _, s := range nextStatuses {
			body += fmt.Sprintf(`<option value="%s">%s</option>`, s, s)
		}
		body += `</select></div>
<div class="form-group"><label>Note</label><input type="text" name="note"></div>
</div>
<button type="submit" class="btn btn-primary btn-small">Update</button>
</form></div>`
	}

	body += `<div class="card"><h3>Timeline</h3><div class="timeline">`
	for _, ev := range order.StatusEvents {
		body += fmt.Sprintf(`<div class="timeline-item"><span class="status">%s</span><span class="time"> — %s</span><p class="text-muted">%s</p></div>`,
			ev.Status, ev.CreatedAt.Format("Jan 2, 3:04 PM"), ev.Note)
	}
	body += `</div></div></div></div>`
	app.renderPage(w, r, "Admin - Order "+order.OrderNumber, body)
}

func (app *App) handleAdminContent(w http.ResponseWriter, r *http.Request) {
	blocks, _ := app.getAllContentBlocks()

	body := `<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin">Dashboard</a>
<a href="/admin/products">Products</a>
<a href="/admin/orders">Orders</a>
<a href="/admin/content" class="active">Content</a>
</nav>
<div class="admin-content">
<h1 class="section-title">Site Content</h1>
<div class="table-wrap"><table class="cart-table"><thead><tr><th>Key</th><th>Title</th><th>Updated</th><th></th></tr></thead><tbody>`

	for _, b := range blocks {
		body += fmt.Sprintf(`<tr><td>%s</td><td>%s</td><td>%s</td><td><a href="/admin/content/edit/%d" class="btn btn-secondary btn-small">Edit</a></td></tr>`,
			b.Key, b.Title, b.UpdatedAt.Format("Jan 2, 2006"), b.ID)
	}
	body += `</tbody></table></div></div></div>`
	app.renderPage(w, r, "Admin - Content", body)
}

func (app *App) handleAdminContentEdit(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/admin/content/edit/")
	id, _ := strconv.ParseInt(idStr, 10, 64)

	if r.Method == "POST" {
		title := sanitizeInput(r.FormValue("title"))
		bodyContent := r.FormValue("body")
		app.DB.Exec("UPDATE site_content_blocks SET title = ?, body = ?, updated_at = ? WHERE id = ?", title, bodyContent, time.Now(), id)
		app.setFlash(w, "Content updated", "success")
		http.Redirect(w, r, "/admin/content", http.StatusSeeOther)
		return
	}

	var b SiteContentBlock
	err := app.DB.QueryRow("SELECT id, key, title, body, updated_at FROM site_content_blocks WHERE id = ?", id).
		Scan(&b.ID, &b.Key, &b.Title, &b.Body, &b.UpdatedAt)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	csrf := app.generateCSRFToken()
	body := fmt.Sprintf(`<div class="admin-layout">
<nav class="admin-sidebar">
<a href="/admin">Dashboard</a>
<a href="/admin/products">Products</a>
<a href="/admin/orders">Orders</a>
<a href="/admin/content" class="active">Content</a>
</nav>
<div class="admin-content">
<h1 class="section-title">Edit: %s</h1>
<div class="card">
<form method="POST" action="/admin/content/edit/%d">
<input type="hidden" name="csrf_token" value="%s">
<div class="form-group"><label>Title</label><input type="text" name="title" value="%s"></div>
<div class="form-group"><label>Body (HTML supported)</label><textarea name="body" rows="10" style="font-family:monospace">%s</textarea></div>
<button type="submit" class="btn btn-primary">Save Content</button>
</form>
</div></div></div>`, b.Key, b.ID, csrf, b.Title, b.Body)

	app.renderPage(w, r, "Edit Content - "+b.Key, body)
}

func (app *App) handleAdminImageDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id, _ := strconv.ParseInt(r.FormValue("product_id"), 10, 64)
	app.DB.Exec("UPDATE products SET image_path = '/static/img/purple-coneflower.svg' WHERE id = ?", id)
	app.setFlash(w, "Image removed", "success")
	http.Redirect(w, r, fmt.Sprintf("/admin/products/edit/%d", id), http.StatusSeeOther)
}

// ===========================================================================
// MAIN - ROUTER AND SERVER
// ===========================================================================

func main() {
	_ = godotenv.Load()
	cfg := LoadConfig()
	db, err := InitDB(cfg.DBPath)
	if err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	defer db.Close()

	app := &App{Config: cfg, DB: db}

	if err := SeedData(db, cfg); err != nil {
		log.Fatalf("Failed to seed data: %v", err)
	}

	app.startBackgroundTasks()

	mux := http.NewServeMux()

	// Static files
	fs := http.FileServer(http.Dir("static"))
	mux.Handle("/static/", http.StripPrefix("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		fs.ServeHTTP(w, r)
	})))

	// Public routes
	mux.HandleFunc("/", app.withCSRF(app.handleHome))
	mux.HandleFunc("/catalog", app.withCSRF(app.handleCatalog))
	mux.HandleFunc("/product/", app.handleProduct)
	mux.HandleFunc("/cart", app.withCSRF(app.handleCart))
	mux.HandleFunc("/cart/add", app.withCSRF(app.handleCartAdd))
	mux.HandleFunc("/cart/update", app.withCSRF(app.handleCartUpdate))
	mux.HandleFunc("/cart/remove", app.withCSRF(app.handleCartRemove))
	mux.HandleFunc("/api/cart/count", app.handleCartCount)
	mux.HandleFunc("/api/validate-address", app.handleAPIValidateAddress)
	mux.HandleFunc("/checkout", app.withCSRF(app.handleCheckout))
	mux.HandleFunc("/checkout/process", app.withCSRF(app.handleCheckoutProcess))
	mux.HandleFunc("/order/success", app.handleOrderSuccess)
	mux.HandleFunc("/webhook/stripe", app.handleStripeWebhook)
	mux.HandleFunc("/page/", app.handlePage)
	mux.HandleFunc("/track", app.withCSRF(app.handleTrack))

	// Auth routes
	mux.HandleFunc("/login", app.withCSRF(app.handleLogin))
	mux.HandleFunc("/register", app.withCSRF(app.handleRegister))
	mux.HandleFunc("/verify-email", app.handleVerifyEmail)
	mux.HandleFunc("/logout", app.handleLogout)

	// Account routes (auth required)
	mux.HandleFunc("/account", app.withAuth(app.handleAccount))
	mux.HandleFunc("/account/address", app.withAuth(app.withCSRF(app.handleAccountAddress)))
	mux.HandleFunc("/account/order/", app.withAuth(app.handleAccountOrder))

	// Admin routes
	mux.HandleFunc("/admin", app.withAdmin(app.handleAdminDashboard))
	mux.HandleFunc("/admin/products", app.withAdmin(app.handleAdminProducts))
	mux.HandleFunc("/admin/products/new", app.withAdmin(app.withCSRF(app.handleAdminProductNew)))
	mux.HandleFunc("/admin/products/edit/", app.withAdmin(app.withCSRF(app.handleAdminProductEdit)))
	mux.HandleFunc("/admin/products/toggle", app.withAdmin(app.withCSRF(app.handleAdminProductToggle)))
	mux.HandleFunc("/admin/products/delete", app.withAdmin(app.withCSRF(app.handleAdminProductDelete)))
	mux.HandleFunc("/admin/products/image/delete", app.withAdmin(app.withCSRF(app.handleAdminImageDelete)))
	mux.HandleFunc("/admin/orders", app.withAdmin(app.handleAdminOrders))
	mux.HandleFunc("/admin/orders/", app.withAdmin(app.withCSRF(app.handleAdminOrderDetail)))
	mux.HandleFunc("/admin/content", app.withAdmin(app.handleAdminContent))
	mux.HandleFunc("/admin/content/edit/", app.withAdmin(app.withCSRF(app.handleAdminContentEdit)))

	server := &http.Server{
		Addr:         cfg.Port,
		Handler:      mux,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	log.Printf("Missouri Native Seedlings starting on %s (%s)", cfg.Port, cfg.BaseURL)
	if err := server.ListenAndServe(); err != nil {
		log.Fatalf("Server error: %v", err)
	}
}
