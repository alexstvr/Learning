# Missouri Native Seedling Co. - Ecommerce

A lightweight, single-binary ecommerce application for selling Missouri native seedlings. Built in Go with SQLite (pure Go, no CGO required). Designed to run anywhere from a Raspberry Pi to a cloud VM.

## Quick Start

### Prerequisites

- Go 1.21 or later

### Setup

```bash
# 1. Copy environment file and customize
cp .env.example .env

# 2. Build
go build -o nativeseedco .

# 3. Run (creates database and seeds sample data on first launch)
./nativeseedco
```

Visit http://localhost:8080 (or whatever PORT is set in `.env`).

### Default Admin Account

- Email: `admin@nativeseedco.local`
- Password: `admin123`

Change these immediately in production via the admin panel.

## Configuration

All configuration is via environment variables. Copy `.env.example` to `.env` and edit as needed. The app loads `.env` automatically on startup.

| Variable | Purpose | Default |
|----------|---------|---------|
| `PORT` | Listen address (include colon) | `:8080` |
| `BASE_URL` | Public URL for emails/links | `http://localhost:8080` |
| `DB_PATH` | SQLite database file path | `./data/nativeseedco.db` |
| `SECRET_KEY` | Cookie/token signing key | Auto-generated (unsafe) |
| `CSRF_SECRET` | CSRF token secret | Auto-generated (unsafe) |
| `SESSION_DURATION` | Login session lifetime | `720h` (30 days) |
| `STRIPE_SECRET_KEY` | Stripe API secret key | (disabled) |
| `STRIPE_PUBLISHABLE_KEY` | Stripe public key | (disabled) |
| `STRIPE_WEBHOOK_SECRET` | Stripe webhook signature | (disabled) |
| `USPS_CLIENT_ID` | USPS Address API client ID | (disabled) |
| `USPS_CLIENT_SECRET` | USPS Address API secret | (disabled) |
| `SMTP_HOST` | SMTP server for emails | (disabled) |
| `SMTP_PORT` | SMTP port | `587` |
| `SMTP_USERNAME` | SMTP login | (disabled) |
| `SMTP_PASSWORD` | SMTP password | (disabled) |
| `SMTP_FROM` | From address for emails | `noreply@nativeseedco.local` |
| `STORE_NAME` | Store display name | `Missouri Native Seedling Co.` |
| `TAX_RATE` | Tax rate (decimal) | `0.07` (7%) |
| `SHIPPING_CENTS` | Flat rate shipping in cents | `799` ($7.99) |
| `FREE_SHIP_MINIMUM_CENTS` | Free shipping threshold | `5000` ($50.00) |

See `.env.example` for the full annotated list.

## Features

### Storefront
- Product catalog with filtering by sunlight, water needs, and search
- Product detail pages with care information
- Shopping cart with live updates (no page reload)
- Guest checkout or registered user checkout
- Account registration at checkout (optional, with explanation of benefits)
- Saved shipping addresses for faster repeat checkout
- Order history and tracking for registered users

### Payments
- Stripe Checkout integration with webhook verification
- Supports refunds from the admin panel
- Guest order access via secure token links

### Address Validation
- Live USPS Address API v3 integration at checkout
- Suggests standardized/corrected addresses in real-time
- One-click to accept USPS suggestion
- Gracefully disabled when USPS keys aren't configured

### Admin Dashboard (`/admin`)
- Overview: today's orders, revenue, low stock alerts
- Product management: add, edit, activate/deactivate, delete
- Image upload with old image cleanup
- Order management: view, update status, add notes
- Content management: edit all site text (hero, FAQ, policies, about)

### Email
- Email verification on registration
- Order confirmation emails
- Shipping notification emails
- All disabled gracefully when SMTP isn't configured

### Technical
- Single binary, no external dependencies at runtime
- Pure Go SQLite driver (no CGO/C compiler needed)
- Automatic database migrations on startup
- CSRF protection on all forms
- PBKDF2-SHA256 password hashing
- Responsive design (mobile to desktop)

## Project Structure

```
nativeseedco/
  main.go          # Entire application (single-file architecture)
  go.mod           # Go module definition
  go.sum           # Dependency checksums
  .env.example     # Annotated environment template
  static/
    app.js         # Client-side JavaScript (cart, validation, filters)
    style.css      # Stylesheet
    img/           # Product images (SVG placeholders + uploads)
  data/
    nativeseedco.db  # SQLite database (created on first run)
```

## Deployment

### Linux / Raspberry Pi

```bash
# Install Go (arm64 example)
wget https://go.dev/dl/go1.21.13.linux-arm64.tar.gz
sudo tar -C /usr/local -xzf go1.21.13.linux-arm64.tar.gz
export PATH=$PATH:/usr/local/go/bin

# Clone and build (no CGO needed)
git clone <repo-url> && cd nativeseedco
go build -o nativeseedco .

# Configure
cp .env.example .env
# Edit .env with your production values

# Run directly
./nativeseedco

# Or run as a systemd service
sudo cp nativeseedco.service /etc/systemd/system/
sudo systemctl enable --now nativeseedco
```

### Windows

```powershell
go build -o nativeseedco.exe .
copy .env.example .env
# Edit .env with your values
.\nativeseedco.exe
```

### Cross-compilation

No CGO means easy cross-compilation:

```bash
# Build for Raspberry Pi from any OS
GOOS=linux GOARCH=arm64 go build -o nativeseedco .

# Build for Windows from Linux/Mac
GOOS=windows GOARCH=amd64 go build -o nativeseedco.exe .
```

## Stripe Setup

1. Create a Stripe account at https://stripe.com
2. Get your API keys from the Stripe Dashboard (use test keys for development)
3. Set in `.env`:
   ```
   STRIPE_SECRET_KEY=sk_test_...
   STRIPE_PUBLISHABLE_KEY=pk_test_...
   ```
4. Set up a webhook endpoint in Stripe Dashboard:
   - URL: `https://yourdomain.com/webhook/stripe`
   - Events: `checkout.session.completed`
5. Copy the webhook signing secret to `.env`:
   ```
   STRIPE_WEBHOOK_SECRET=whsec_...
   ```

Without Stripe configured, the checkout form will still render but payment processing will fail.

## USPS Address Validation Setup

1. Register at https://developer.usps.com (free)
2. Create an application to get OAuth credentials
3. Set in `.env`:
   ```
   USPS_CLIENT_ID=your-client-id
   USPS_CLIENT_SECRET=your-client-secret
   ```

When configured, the checkout page will validate addresses in real-time as users fill in their shipping information. When not configured, checkout works normally without validation.

## Database

The app uses SQLite with WAL mode for concurrent reads. The database file is created automatically on first run at the path specified by `DB_PATH`.

- Schema is applied via `CREATE TABLE IF NOT EXISTS` statements
- Migrations run automatically on startup (tracked in a `migrations` table)
- Sample products and an admin user are seeded on first run
- To reset: delete the database file and restart

## Running Tests

```bash
go test -v ./...
```

## License

Internal use only.
