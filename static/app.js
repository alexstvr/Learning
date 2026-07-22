(function() {
  'use strict';

  function updateCartBadge() {
    var badge = document.querySelector('.cart-badge .count');
    if (!badge) return;
    fetch('/api/cart/count')
      .then(function(r) { return r.json(); })
      .then(function(data) {
        badge.textContent = data.count || '0';
        badge.style.display = data.count > 0 ? 'inline-flex' : 'none';
      })
      .catch(function() {});
  }

  function addToCart(productId, qty) {
    var form = new FormData();
    form.append('product_id', productId);
    form.append('qty', qty || 1);
    var csrfMeta = document.querySelector('meta[name="csrf-token"]');
    var headers = {};
    if (csrfMeta) headers['X-CSRF-Token'] = csrfMeta.content;
    fetch('/cart/add', { method: 'POST', body: form, headers: headers })
      .then(function(r) {
        if (r.ok) {
          updateCartBadge();
          showToast('Added to cart!');
        } else {
          r.text().then(function(t) { showToast(t || 'Could not add to cart', true); });
        }
      })
      .catch(function() { showToast('Network error', true); });
  }

  function showToast(msg, isError) {
    var el = document.createElement('div');
    el.className = 'toast' + (isError ? ' toast-error' : '');
    el.textContent = msg;
    el.style.cssText = 'position:fixed;bottom:24px;right:24px;padding:12px 20px;border-radius:8px;' +
      'background:' + (isError ? 'var(--danger)' : 'var(--accent)') + ';color:#fff;font-weight:600;' +
      'font-size:var(--text-sm);z-index:9999;animation:fadeIn .2s;box-shadow:var(--shadow-lg)';
    document.body.appendChild(el);
    setTimeout(function() { el.remove(); }, 3000);
  }

  document.addEventListener('DOMContentLoaded', function() {
    updateCartBadge();

    document.addEventListener('click', function(e) {
      var btn = e.target.closest('[data-add-to-cart]');
      if (btn) {
        e.preventDefault();
        addToCart(btn.dataset.addToCart, btn.dataset.qty || 1);
      }
    });

    // Quantity controls on cart page
    document.addEventListener('click', function(e) {
      var btn = e.target.closest('.qty-btn');
      if (!btn) return;
      e.preventDefault();
      var form = btn.closest('form');
      if (form) form.submit();
    });

    // Catalog filter auto-submit
    var filterForm = document.getElementById('catalog-filters');
    if (filterForm) {
      filterForm.addEventListener('change', function() { filterForm.submit(); });
      var searchInput = filterForm.querySelector('input[name="q"]');
      if (searchInput) {
        var timer;
        searchInput.addEventListener('input', function() {
          clearTimeout(timer);
          timer = setTimeout(function() { filterForm.submit(); }, 400);
        });
      }
    }

    // Image upload preview
    var imgInput = document.querySelector('input[name="image"]');
    if (imgInput) {
      imgInput.addEventListener('change', function() {
        var preview = document.getElementById('img-preview');
        if (preview && this.files[0]) {
          var reader = new FileReader();
          reader.onload = function(e) { preview.src = e.target.result; preview.style.display = 'block'; };
          reader.readAsDataURL(this.files[0]);
        }
      });
    }

    // USPS Address Validation (live on checkout)
    var addressInput = document.querySelector('form[action="/checkout/process"] input[name="address"]');
    if (addressInput) {
      var cityInput = document.querySelector('input[name="city"]');
      var stateInput = document.querySelector('input[name="state"]');
      var zipInput = document.querySelector('input[name="zip"]');
      var validateTimer;
      var suggestionBox = document.createElement('div');
      suggestionBox.id = 'usps-suggestion';
      suggestionBox.style.cssText = 'display:none;margin-top:12px;padding:12px 16px;border-radius:8px;background:var(--bg-alt,#f8f8f5);border:1px solid var(--accent,#4a7c3f)';
      zipInput.parentNode.parentNode.insertAdjacentElement('afterend', suggestionBox);

      function validateAddress() {
        var street = addressInput.value.trim();
        var city = cityInput.value.trim();
        var state = stateInput.value.trim();
        var zip = zipInput.value.trim();
        if (!street || !city || !state || zip.length < 5) {
          suggestionBox.style.display = 'none';
          return;
        }
        fetch('/api/validate-address?street=' + encodeURIComponent(street) +
              '&city=' + encodeURIComponent(city) +
              '&state=' + encodeURIComponent(state) +
              '&zip=' + encodeURIComponent(zip))
          .then(function(r) { return r.json(); })
          .then(function(data) {
            if (!data.enabled || data.error) {
              suggestionBox.style.display = 'none';
              return;
            }
            var a = data.address;
            var suggested = a.streetAddress + ', ' + a.city + ', ' + a.state + ' ' + a.ZIPCode;
            if (a.ZIPPlus4) suggested += '-' + a.ZIPPlus4;
            var current = street.toUpperCase() + ', ' + city.toUpperCase() + ', ' + state.toUpperCase() + ' ' + zip;
            var normalized = a.streetAddress + ', ' + a.city + ', ' + a.state + ' ' + a.ZIPCode;
            if (current === normalized) {
              suggestionBox.innerHTML = '<span style="color:var(--accent,#4a7c3f);font-weight:600">&#10003; Address verified by USPS</span>';
              suggestionBox.style.display = 'block';
            } else {
              suggestionBox.innerHTML = '<p style="margin:0 0 8px;font-weight:600">USPS suggested address:</p>' +
                '<p style="margin:0 0 8px">' + suggested + '</p>' +
                '<button type="button" id="usps-accept" class="btn btn-primary btn-small">Use suggested address</button>';
              suggestionBox.style.display = 'block';
              document.getElementById('usps-accept').addEventListener('click', function() {
                addressInput.value = a.streetAddress;
                cityInput.value = a.city;
                stateInput.value = a.state;
                zipInput.value = a.ZIPPlus4 ? a.ZIPCode + '-' + a.ZIPPlus4 : a.ZIPCode;
                suggestionBox.innerHTML = '<span style="color:var(--accent,#4a7c3f);font-weight:600">&#10003; Address verified by USPS</span>';
              });
            }
          })
          .catch(function() { suggestionBox.style.display = 'none'; });
      }

      [addressInput, cityInput, stateInput, zipInput].forEach(function(input) {
        input.addEventListener('blur', function() {
          clearTimeout(validateTimer);
          validateTimer = setTimeout(validateAddress, 300);
        });
      });

      zipInput.addEventListener('input', function() {
        clearTimeout(validateTimer);
        if (zipInput.value.trim().length >= 5) {
          validateTimer = setTimeout(validateAddress, 500);
        }
      });
    }
  });

  window.NativeSeedCo = { addToCart: addToCart, updateCartBadge: updateCartBadge };
})();
