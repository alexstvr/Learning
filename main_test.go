package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func setupTestApp(t *testing.T) *App {
	t.Helper()
	db, err := InitDB(":memory:")
	if err != nil {
		t.Fatalf("Failed to init test DB: %v", err)
	}
	cfg := &Config{
		Port:            ":0",
		BaseURL:         "http://localhost:8080",
		Environment:     "development",
		SecretKey:       "test-secret-key-for-testing-only",
		CSRFSecret:      "test-csrf-secret",
		SessionDuration: 24 * time.Hour,
		DBPath:          ":memory:",
		StoreName:       "Test Store",
		TaxRate:         0.08,
		ShippingCents:   599,
		FreeShipMinimum: 5000,
	}
	app := &App{Config: cfg, DB: db}
	if err := SeedData(db, cfg); err != nil {
		t.Fatalf("Failed to seed: %v", err)
	}
	return app
}

// ============================================================
// AUTH TESTS
// ============================================================

func TestPasswordHashing(t *testing.T) {
	salt := generateRandomString(16)
	hash := hashPassword("mypassword123", salt)

	if !verifyPassword("mypassword123", salt, hash) {
		t.Error("verifyPassword should return true for correct password")
	}
	if verifyPassword("wrongpassword", salt, hash) {
		t.Error("verifyPassword should return false for wrong password")
	}
	if verifyPassword("mypassword123", "wrongsalt", hash) {
		t.Error("verifyPassword should return false for wrong salt")
	}
}

func TestCSRFToken(t *testing.T) {
	secret := "test-csrf-secret-123"
	token := makeCSRFToken(secret)
	if token == "" {
		t.Fatal("CSRF token should not be empty")
	}
	if !checkCSRFToken(token, secret) {
		t.Error("Valid CSRF token should validate")
	}
	if checkCSRFToken(token, "wrong-secret") {
		t.Error("CSRF token should not validate with wrong secret")
	}
	if checkCSRFToken("garbage", secret) {
		t.Error("Garbage token should not validate")
	}
}

func TestSignedTokens(t *testing.T) {
	secret := "test-token-secret"

	token := createSignedToken("user123", secret, 1*time.Hour)
	payload, valid := validateSignedToken(token, secret)
	if !valid {
		t.Error("Fresh signed token should be valid")
	}
	if payload != "user123" {
		t.Errorf("Expected payload 'user123', got '%s'", payload)
	}

	_, valid = validateSignedToken(token, "wrong-secret")
	if valid {
		t.Error("Token should not validate with wrong secret")
	}

	expiredToken := createSignedToken("user456", secret, -1*time.Hour)
	_, valid = validateSignedToken(expiredToken, secret)
	if valid {
		t.Error("Expired token should not validate")
	}
}

func TestUserRegistrationAndLogin(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	salt := generateRandomString(16)
	hash := hashPassword("testpass123", salt)
	_, err := app.DB.Exec(
		"INSERT INTO users (email, password_hash, salt, name, role, email_verified) VALUES (?, ?, ?, ?, 'customer', 1)",
		"test@example.com", hash, salt, "Test User")
	if err != nil {
		t.Fatalf("Failed to insert test user: %v", err)
	}

	var user User
	err = app.DB.QueryRow("SELECT id, email, name, role, email_verified FROM users WHERE email = ?", "test@example.com").
		Scan(&user.ID, &user.Email, &user.Name, &user.Role, &user.EmailVerified)
	if err != nil {
		t.Fatalf("Failed to query user: %v", err)
	}
	if user.Email != "test@example.com" || user.Name != "Test User" {
		t.Error("User data mismatch")
	}
	if !user.EmailVerified {
		t.Error("User should be email verified")
	}

	token, err := app.createSession(user.ID)
	if err != nil {
		t.Fatalf("Failed to create session: %v", err)
	}
	if token == "" {
		t.Error("Session token should not be empty")
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	foundUser := app.getUserFromSession(req)
	if foundUser == nil {
		t.Fatal("getUserFromSession should return user")
	}
	if foundUser.ID != user.ID {
		t.Error("getUserFromSession returned wrong user")
	}
}

func TestEmailVerificationFlow(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	salt := generateRandomString(16)
	hash := hashPassword("testpass", salt)
	res, _ := app.DB.Exec(
		"INSERT INTO users (email, password_hash, salt, name, role, email_verified) VALUES (?, ?, ?, ?, 'customer', 0)",
		"unverified@example.com", hash, salt, "Unverified")
	userID, _ := res.LastInsertId()

	verifyToken := generateRandomString(32)
	app.DB.Exec("INSERT INTO email_verification_tokens (user_id, token, expires_at) VALUES (?, ?, ?)",
		userID, verifyToken, time.Now().Add(24*time.Hour))

	req := httptest.NewRequest("GET", "/verify-email?token="+verifyToken, nil)
	w := httptest.NewRecorder()
	app.handleVerifyEmail(w, req)

	if w.Code != http.StatusSeeOther {
		t.Errorf("Expected redirect, got %d", w.Code)
	}

	var verified bool
	app.DB.QueryRow("SELECT email_verified FROM users WHERE id = ?", userID).Scan(&verified)
	if !verified {
		t.Error("User should be verified after token use")
	}
}

// ============================================================
// ORDER FLOW TESTS
// ============================================================

func TestOrderCreationAndStatusTransitions(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	orderNum := generateOrderNumber()
	res, err := app.DB.Exec(`
		INSERT INTO orders (email, order_number, status, subtotal_cents, shipping_cents, tax_cents, total_cents,
			shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip, guest_token)
		VALUES (?, ?, 'new', 1499, 599, 120, 2218, 'John Doe', '123 Main St', 'Springfield', 'MO', '65801', 'abc123')`,
		"john@example.com", orderNum)
	if err != nil {
		t.Fatalf("Failed to create order: %v", err)
	}
	orderID, _ := res.LastInsertId()

	app.DB.Exec("INSERT INTO order_status_events (order_id, status, note) VALUES (?, 'new', 'Order placed')", orderID)

	if err := app.updateOrderStatus(orderID, "fulfillment_in_progress", "Started packing"); err != nil {
		t.Errorf("Transition to fulfillment_in_progress should succeed: %v", err)
	}

	if err := app.updateOrderStatus(orderID, "completed", ""); err == nil {
		t.Error("Direct transition from fulfillment_in_progress to completed should fail")
	}

	if err := app.updateOrderStatus(orderID, "fulfilled", "Packed and ready"); err != nil {
		t.Errorf("Transition to fulfilled should succeed: %v", err)
	}
	if err := app.updateOrderStatus(orderID, "shipped", "Tracking: 1234"); err != nil {
		t.Errorf("Transition to shipped should succeed: %v", err)
	}
	if err := app.updateOrderStatus(orderID, "completed", "Delivered"); err != nil {
		t.Errorf("Transition to completed should succeed: %v", err)
	}

	order, err := app.getOrderByNumber(orderNum)
	if err != nil {
		t.Fatalf("Failed to get order: %v", err)
	}
	if order.Status != "completed" {
		t.Errorf("Expected status 'completed', got '%s'", order.Status)
	}
	if len(order.StatusEvents) < 4 {
		t.Errorf("Expected at least 4 status events, got %d", len(order.StatusEvents))
	}
}

func TestInvalidStatusTransitions(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	res, _ := app.DB.Exec(`
		INSERT INTO orders (email, order_number, status, subtotal_cents, shipping_cents, tax_cents, total_cents,
			shipping_name, shipping_address, shipping_city, shipping_state, shipping_zip, guest_token)
		VALUES ('a@b.com', 'TST-001', 'new', 100, 0, 0, 100, 'X', 'X', 'X', 'MO', '65801', 'x')`)
	orderID, _ := res.LastInsertId()

	tests := []struct {
		from, to string
	}{
		{"new", "shipped"},
		{"new", "completed"},
		{"new", "fulfilled"},
	}
	for _, tt := range tests {
		app.DB.Exec("UPDATE orders SET status = ? WHERE id = ?", tt.from, orderID)
		if err := app.updateOrderStatus(orderID, tt.to, ""); err == nil {
			t.Errorf("Transition %s -> %s should be invalid", tt.from, tt.to)
		}
	}
}

// ============================================================
// INVENTORY TESTS
// ============================================================

func TestInventoryReserveAndRestore(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	var productID int64
	var initialStock int
	app.DB.QueryRow("SELECT id, stock FROM products LIMIT 1").Scan(&productID, &initialStock)

	err := app.reserveStock(productID, 3, 1)
	if err != nil {
		t.Fatalf("reserveStock failed: %v", err)
	}

	var newStock int
	app.DB.QueryRow("SELECT stock FROM products WHERE id = ?", productID).Scan(&newStock)
	if newStock != initialStock-3 {
		t.Errorf("Expected stock %d, got %d", initialStock-3, newStock)
	}

	err = app.reserveStock(productID, initialStock, 2)
	if err == nil {
		t.Error("reserveStock should fail when requesting more than available")
	}

	err = app.restoreStock(productID, 3, 1)
	if err != nil {
		t.Fatalf("restoreStock failed: %v", err)
	}

	app.DB.QueryRow("SELECT stock FROM products WHERE id = ?", productID).Scan(&newStock)
	if newStock != initialStock {
		t.Errorf("Expected stock %d after restore, got %d", initialStock, newStock)
	}

	var eventCount int
	app.DB.QueryRow("SELECT COUNT(*) FROM inventory_events WHERE product_id = ?", productID).Scan(&eventCount)
	if eventCount < 2 {
		t.Errorf("Expected at least 2 inventory events, got %d", eventCount)
	}
}

func TestPreventOverselling(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	res, _ := app.DB.Exec(`INSERT INTO products (name, slug, description, price_cents, stock, image_path, is_native, sunlight, water_needs, active)
		VALUES ('Limited Plant', 'limited-plant', 'Only 2 in stock', 999, 2, '/img/x.svg', 1, 'full', 'low', 1)`)
	pid, _ := res.LastInsertId()

	if err := app.reserveStock(pid, 2, 100); err != nil {
		t.Fatalf("Should reserve all stock: %v", err)
	}
	if err := app.reserveStock(pid, 1, 101); err == nil {
		t.Error("Should fail - stock is 0")
	}
}

// ============================================================
// WEBHOOK VERIFICATION TESTS
// ============================================================

func TestStripeWebhookSignatureVerification(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()
	app.Config.StripeWebhookSecret = "whsec_test_secret_123"

	payload := []byte(`{"id":"evt_1","type":"checkout.session.completed","data":{"object":{"id":"cs_1"}}}`)
	timestamp := fmt.Sprintf("%d", time.Now().Unix())
	signedPayload := timestamp + "." + string(payload)
	mac := hmac.New(sha256.New, []byte(app.Config.StripeWebhookSecret))
	mac.Write([]byte(signedPayload))
	sig := hex.EncodeToString(mac.Sum(nil))
	sigHeader := fmt.Sprintf("t=%s,v1=%s", timestamp, sig)

	event, err := app.VerifyStripeWebhookSignature(payload, sigHeader)
	if err != nil {
		t.Fatalf("Valid webhook should verify: %v", err)
	}
	if event == nil {
		t.Fatal("Event should not be nil")
	}

	_, err = app.VerifyStripeWebhookSignature(payload, "t=123,v1=invalidsig")
	if err == nil {
		t.Error("Invalid signature should fail verification")
	}

	_, err = app.VerifyStripeWebhookSignature([]byte("tampered"), sigHeader)
	if err == nil {
		t.Error("Tampered payload should fail verification")
	}
}

// ============================================================
// CART TESTS
// ============================================================

func TestCartOperations(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	var productID int64
	app.DB.QueryRow("SELECT id FROM products WHERE active = 1 LIMIT 1").Scan(&productID)

	form := url.Values{}
	form.Set("product_id", fmt.Sprintf("%d", productID))
	form.Set("qty", "2")
	form.Set("csrf_token", app.generateCSRFToken())

	req := httptest.NewRequest("POST", "/cart/add", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	app.handleCartAdd(w, req)

	cookies := w.Result().Cookies()
	var cartCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "cart_token" {
			cartCookie = c
			break
		}
	}
	if cartCookie == nil {
		t.Fatal("Expected cart_token cookie to be set")
	}

	req2 := httptest.NewRequest("GET", "/api/cart/count", nil)
	req2.AddCookie(cartCookie)
	w2 := httptest.NewRecorder()
	app.handleCartCount(w2, req2)

	if !strings.Contains(w2.Body.String(), `"count":2`) {
		t.Errorf("Expected cart count 2, got: %s", w2.Body.String())
	}
}

// ============================================================
// VALIDATION TESTS
// ============================================================

func TestEmailValidation(t *testing.T) {
	valid := []string{"a@b.co", "user@example.com", "test+tag@gmail.com"}
	invalid := []string{"", "a", "a@", "@b.c", "no-at-sign", "a@b"}

	for _, e := range valid {
		if !isValidEmail(e) {
			t.Errorf("Expected '%s' to be valid", e)
		}
	}
	for _, e := range invalid {
		if isValidEmail(e) {
			t.Errorf("Expected '%s' to be invalid", e)
		}
	}
}

func TestZipValidation(t *testing.T) {
	valid := []string{"65801", "90210", "10001-1234"}
	invalid := []string{"", "1234", "ABCDE", "1234567890", "12345-"}

	for _, z := range valid {
		if !isValidZip(z) {
			t.Errorf("Expected '%s' to be valid", z)
		}
	}
	for _, z := range invalid {
		if isValidZip(z) {
			t.Errorf("Expected '%s' to be invalid", z)
		}
	}
}

func TestSlugify(t *testing.T) {
	tests := []struct{ in, out string }{
		{"Purple Coneflower", "purple-coneflower"},
		{"  Black-Eyed Susan  ", "black-eyed-susan"},
		{"Missouri's Best!", "missouris-best"},
		{"hello___world", "hello-world"},
	}
	for _, tt := range tests {
		got := slugify(tt.in)
		if got != tt.out {
			t.Errorf("slugify(%q) = %q, want %q", tt.in, got, tt.out)
		}
	}
}

// ============================================================
// HTTP HANDLER TESTS
// ============================================================

func TestHomePageReturns200(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	req := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	app.handleHome(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Missouri Native") {
		t.Error("Home page should contain store branding")
	}
	if !strings.Contains(body, "Native Spotlight") {
		t.Error("Home page should contain native spotlight section")
	}
}

func TestCatalogPageReturns200(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	req := httptest.NewRequest("GET", "/catalog", nil)
	w := httptest.NewRecorder()
	app.handleCatalog(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "Seedling Catalog") {
		t.Error("Catalog page should contain title")
	}
	if !strings.Contains(body, "Purple Coneflower") {
		t.Error("Catalog should contain seeded product")
	}
}

func TestCatalogFiltering(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	req := httptest.NewRequest("GET", "/catalog?type=native", nil)
	w := httptest.NewRecorder()
	app.handleCatalog(w, req)

	body := w.Body.String()
	if strings.Contains(body, "Non-Native") {
		t.Error("Native filter should not show non-native products")
	}
}

func TestProductPageReturns200(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	req := httptest.NewRequest("GET", "/product/purple-coneflower", nil)
	w := httptest.NewRecorder()
	app.handleProduct(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected 200, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "Purple Coneflower") {
		t.Error("Product page should show product name")
	}
}

func TestProductPageNotFound(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	req := httptest.NewRequest("GET", "/product/nonexistent", nil)
	w := httptest.NewRecorder()
	app.handleProduct(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("Expected 404, got %d", w.Code)
	}
}

func TestAdminRequiresAuth(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	req := httptest.NewRequest("GET", "/admin", nil)
	w := httptest.NewRecorder()
	app.withAdmin(app.handleAdminDashboard)(w, req)

	if w.Code != http.StatusForbidden {
		t.Errorf("Expected 403 without auth, got %d", w.Code)
	}
}

func TestContentBlocks(t *testing.T) {
	app := setupTestApp(t)
	defer app.DB.Close()

	heroTitle := app.getContentBlock("hero_title")
	if heroTitle == "" {
		t.Error("hero_title content block should exist after seeding")
	}

	blocks, err := app.getAllContentBlocks()
	if err != nil {
		t.Fatalf("getAllContentBlocks failed: %v", err)
	}
	if len(blocks) < 5 {
		t.Errorf("Expected at least 5 content blocks, got %d", len(blocks))
	}
}
