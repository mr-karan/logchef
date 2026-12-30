package server

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/alerts"
	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/notify"
	"github.com/mr-karan/logchef/internal/oauth"
	"github.com/mr-karan/logchef/internal/reports"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// SystemSettingResponse represents a setting in API responses.
type SystemSettingResponse struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	ValueType   string `json:"value_type"`
	Category    string `json:"category"`
	Description string `json:"description,omitempty"`
	IsSensitive bool   `json:"is_sensitive"`
	MaskedValue string `json:"masked_value,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// UpdateSettingRequest represents a request to update a setting.
type UpdateSettingRequest struct {
	Value       string `json:"value"`
	ValueType   string `json:"value_type"`
	Category    string `json:"category"`
	Description string `json:"description"`
	IsSensitive bool   `json:"is_sensitive"`
}

// SettingsByCategoryResponse groups settings by category.
type SettingsByCategoryResponse struct {
	Category string                  `json:"category"`
	Settings []SystemSettingResponse `json:"settings"`
}

// handleListSettings returns all system settings grouped by category.
// GET /api/v1/admin/settings
func (s *Server) handleListSettings(c fiber.Ctx) error {
	settings, err := s.store.ListSettings(c.Context())
	if err != nil {
		s.log.Error("failed to list settings", "error", err)
		return SendError(c, fiber.StatusInternalServerError, "failed to retrieve settings")
	}

	reveal := c.Locals("auth_method") == "session"
	// Group settings by category
	categoriesMap := make(map[string][]SystemSettingResponse)
	for i := range settings {
		response := settingToResponse(reveal, settings[i])
		categoriesMap[settings[i].Category] = append(categoriesMap[settings[i].Category], response)
	}

	// Convert map to slice for ordered response
	var result []SettingsByCategoryResponse
	for category, items := range categoriesMap {
		result = append(result, SettingsByCategoryResponse{
			Category: category,
			Settings: items,
		})
	}

	return SendSuccess(c, fiber.StatusOK, result)
}

// handleListSettingsByCategory returns settings for a specific category.
// GET /api/v1/admin/settings/category/:category
func (s *Server) handleListSettingsByCategory(c fiber.Ctx) error {
	category := c.Params("category")
	if category == "" {
		return SendError(c, fiber.StatusBadRequest, "category parameter is required")
	}

	settings, err := s.store.ListSettingsByCategory(c.Context(), category)
	if err != nil {
		s.log.Error("failed to list settings by category", "category", category, "error", err)
		return SendError(c, fiber.StatusInternalServerError, "failed to retrieve settings")
	}

	reveal := c.Locals("auth_method") == "session"
	var response []SystemSettingResponse
	for i := range settings {
		response = append(response, settingToResponse(reveal, settings[i]))
	}

	return SendSuccess(c, fiber.StatusOK, response)
}

// handleGetSetting returns a specific setting by key.
// GET /api/v1/admin/settings/:key
func (s *Server) handleGetSetting(c fiber.Ctx) error {
	key := c.Params("key")
	if key == "" {
		return SendError(c, fiber.StatusBadRequest, "key parameter is required")
	}

	settings, err := s.store.ListSettings(c.Context())
	if err != nil {
		s.log.Error("failed to get setting", "key", key, "error", err)
		return SendError(c, fiber.StatusInternalServerError, "failed to retrieve setting")
	}
	reveal := c.Locals("auth_method") == "session"
	for _, setting := range settings {
		if setting.Key == key {
			response := settingToResponse(reveal, setting)
			return SendSuccess(c, fiber.StatusOK, fiber.Map{"key": key, "value": response.Value})
		}
	}
	return SendError(c, fiber.StatusNotFound, "setting not found")
}

// handleUpdateSetting updates or creates a setting.
// PUT /api/v1/admin/settings/:key
func (s *Server) handleUpdateSetting(c fiber.Ctx) error {
	// Get user from context
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	key := c.Params("key")
	if key == "" {
		return SendError(c, fiber.StatusBadRequest, "key parameter is required")
	}

	var req UpdateSettingRequest
	if err := c.Bind().Body(&req); err != nil {
		return SendError(c, fiber.StatusBadRequest, "invalid request body")
	}

	if !s.allowSettingWrite(c, key, req.IsSensitive) {
		return nil
	}

	// Validate the setting value based on its type
	if err := s.validateSettingValue(req.Value, req.ValueType); err != nil {
		return SendError(c, fiber.StatusBadRequest, fmt.Sprintf("invalid value: %v", err))
	}

	// Validate category
	validCategories := map[string]bool{"alerts": true, "ai": true, "auth": true, "server": true, "reports": true}
	if !validCategories[req.Category] {
		return SendError(c, fiber.StatusBadRequest, "invalid category (must be: alerts, ai, auth, server, or reports)")
	}

	// Additional validation for specific settings
	if err := s.validateSpecificSetting(key, req.Value); err != nil {
		return SendError(c, fiber.StatusBadRequest, fmt.Sprintf("validation failed: %v", err))
	}

	err := s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
		before, after, err := core.UpdateSetting(c.Context(), tx, &models.SystemSetting{
			Key: key, Value: req.Value, ValueType: req.ValueType, Category: req.Category,
			Description: req.Description, IsSensitive: req.IsSensitive,
		})
		if err != nil {
			return err
		}
		var beforeFields *audit.Fields
		if before != nil {
			beforeFields = audit.SettingFields(before)
		}
		auditSet(c, audit.SettingTarget(key), beforeFields, audit.SettingFields(after))
		return nil
	})
	if err != nil {
		s.log.Error("failed to update setting", "key", key, "error", err)
		return SendError(c, fiber.StatusInternalServerError, "failed to update setting")
	}

	if s.oauth != nil && (key == oauth.SettingWritesEnabled || key == oauth.SettingAllowDCRWrites) {
		s.oauth.InvalidateWritePolicyCache()
	}

	s.log.Info("setting updated", "key", key, "user", user.Email)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "setting updated successfully", "key": key})
}

// handleDeleteSetting deletes a setting.
// DELETE /api/v1/admin/settings/:key
func (s *Server) handleDeleteSetting(c fiber.Ctx) error {
	// Get user from context
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	key := c.Params("key")
	if key == "" {
		return SendError(c, fiber.StatusBadRequest, "key parameter is required")
	}

	if !s.allowSettingWrite(c, key, false) {
		return nil
	}

	err := s.auditedTx(c, fiber.StatusOK, func(tx store.StoreOps) error {
		deleted, err := core.DeleteSetting(c.Context(), tx, key)
		if err != nil {
			return err
		}
		auditSet(c, audit.SettingTarget(key), audit.SettingFields(deleted), nil)
		return nil
	})
	if err != nil {
		if errors.Is(err, core.ErrSettingNotFound) {
			return SendError(c, fiber.StatusNotFound, "setting not found")
		}
		s.log.Error("failed to delete setting", "key", key, "error", err)
		return SendError(c, fiber.StatusInternalServerError, "failed to delete setting")
	}

	if s.oauth != nil && (key == oauth.SettingWritesEnabled || key == oauth.SettingAllowDCRWrites) {
		s.oauth.InvalidateWritePolicyCache()
	}

	s.log.Info("setting deleted", "key", key, "user", user.Email)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{"message": "setting deleted successfully"})
}

func (s *Server) allowSettingWrite(c fiber.Ctx, _ string, _ bool) bool {
	if c.Locals("auth_method") == "session" {
		return true
	}
	s.sendLoadFailure(c, fiber.StatusUnauthorized, "This action requires a browser session. Complete it in the Logchef web UI at "+uiPageSettings+".", models.SessionRequiredErrorType)
	return false
}

// settingToResponse converts a database setting to API response format.
func settingToResponse(reveal bool, setting *models.SystemSetting) SystemSettingResponse {
	response := SystemSettingResponse{
		Key:         setting.Key,
		Value:       setting.Value,
		ValueType:   setting.ValueType,
		Category:    setting.Category,
		Description: setting.Description,
		IsSensitive: setting.IsSensitive,
		CreatedAt:   setting.CreatedAt.Format(time.RFC3339),
		UpdatedAt:   setting.UpdatedAt.Format(time.RFC3339),
	}

	// Mask sensitive values in responses.
	if response.IsSensitive && response.Value != "" {
		response.MaskedValue = "********"
		if !reveal {
			response.Value = response.MaskedValue
		}
	}

	return response
}

// validateSettingValue validates a setting value based on its type.
func (s *Server) validateSettingValue(value, valueType string) error {
	switch valueType {
	case "boolean":
		_, err := strconv.ParseBool(value)
		return err
	case "number":
		_, err := strconv.ParseFloat(value, 64)
		return err
	case "duration":
		return validatePositiveDuration(value)
	case "string":
		return nil // Strings are always valid
	default:
		return fmt.Errorf("invalid value_type: %s (must be: string, number, boolean, or duration)", valueType)
	}
}

// validateSpecificSetting performs additional validation for specific settings.
func (s *Server) validateSpecificSetting(key, value string) error {
	validator, ok := specificSettingValidators[key]
	if !ok {
		return nil
	}
	return validator(value)
}

var specificSettingValidators = map[string]func(string) error{
	"auth.session_duration":        validatePositiveDuration,
	"auth.default_token_expiry":    validatePositiveDuration,
	"alerts.default_lookback":      validatePositiveDuration,
	"alerts.request_timeout":       validatePositiveDuration,
	"alerts.external_url":          validateOptionalURL,
	"alerts.frontend_url":          validateOptionalURL,
	"server.frontend_url":          validateOptionalURL,
	"ai.base_url":                  validateOptionalURL,
	"alerts.smtp_port":             validateNonNegativeInt,
	"alerts.history_limit":         validatePositiveInt,
	"auth.max_concurrent_sessions": validatePositiveInt,
	"ai.max_tokens":                validatePositiveInt,
	"alerts.smtp_security":         validateSMTPSecurity,
	"alerts.smtp_from":             validateEmailAddress,
	"alerts.smtp_reply_to":         validateEmailAddress,
	"ai.temperature":               validateTemperature,
	"ai.reasoning_effort":          validateReasoningEffort,
	// A stored value that does not parse would stop every report run that
	// has an external recipient, so a bad one is refused here.
	core.SettingReportsExternalRecipients: validateBoolean,
	core.SettingReportsAllowedEmailDomains: func(value string) error {
		_, err := reports.ParseAllowedDomains(value)
		return err
	},
	oauth.SettingWritesEnabled:  validateBoolean,
	oauth.SettingAllowDCRWrites: validateBoolean,
}

func validateBoolean(value string) error {
	if _, err := strconv.ParseBool(value); err != nil {
		return fmt.Errorf("must be true or false")
	}
	return nil
}

// validateReasoningEffort accepts the reasoning effort levels, or an
// empty value meaning "leave it to the model default".
func validateReasoningEffort(value string) error {
	if value == "" {
		return nil
	}
	if !slices.Contains(config.ValidReasoningEfforts, value) {
		return fmt.Errorf("must be one of %v (or empty for the model default)", config.ValidReasoningEfforts)
	}
	return nil
}

func validatePositiveDuration(value string) error {
	duration, err := time.ParseDuration(value)
	if err != nil {
		return err
	}
	if duration <= 0 {
		return fmt.Errorf("duration must be greater than 0")
	}
	return nil
}

func validateOptionalURL(value string) error {
	if value == "" {
		return nil
	}
	parsedURL, err := url.Parse(value)
	if err != nil {
		return fmt.Errorf("invalid URL format")
	}
	if (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Hostname() == "" {
		return fmt.Errorf("URL must be an absolute http or https URL with a host")
	}
	return nil
}

func validateNonNegativeInt(value string) error {
	intVal, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("must be a valid integer")
	}
	if intVal < 0 {
		return fmt.Errorf("must be 0 or greater")
	}
	return nil
}

func validatePositiveInt(value string) error {
	intVal, err := strconv.Atoi(value)
	if err != nil {
		return fmt.Errorf("must be a valid integer")
	}
	if intVal <= 0 {
		return fmt.Errorf("must be greater than 0")
	}
	return nil
}

func validateSMTPSecurity(value string) error {
	if value == "" {
		return nil
	}
	security := strings.ToLower(value)
	if security != "none" && security != "starttls" && security != "tls" {
		return fmt.Errorf("smtp_security must be none, starttls, or tls")
	}
	return nil
}

func validateEmailAddress(value string) error {
	if value == "" {
		return nil
	}
	if _, err := mail.ParseAddress(value); err != nil {
		return fmt.Errorf("must be an email address, such as logchef@example.com or Logchef <logchef@example.com>")
	}
	return nil
}

func validateTemperature(value string) error {
	floatVal, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fmt.Errorf("must be a valid number")
	}
	if floatVal < 0.0 || floatVal > 1.0 {
		return fmt.Errorf("must be between 0.0 and 1.0")
	}
	return nil
}

// TestEmailRequest represents a request to send a test email.
type TestEmailRequest struct {
	RecipientEmail string `json:"recipient_email"`
}

// handleTestEmail sends a test email to verify SMTP configuration.
// POST /api/v1/admin/settings/test-email
func (s *Server) handleTestEmail(c fiber.Ctx) error {
	// Get current user for default recipient and audit log
	user := currentUser(c)
	if user == nil {
		s.log.Error("user not found in context despite requireAuth middleware")
		return SendError(c, fiber.StatusInternalServerError, "Error retrieving user context")
	}

	var req TestEmailRequest
	if err := c.Bind().Body(&req); err != nil {
		// Allow empty body - will use current user's email
		req = TestEmailRequest{}
	}

	// Default to current user's email if not provided
	recipientEmail := strings.TrimSpace(req.RecipientEmail)
	if recipientEmail == "" {
		recipientEmail = user.Email
	}

	// Validate email format
	if !strings.Contains(recipientEmail, "@") {
		return SendError(c, fiber.StatusBadRequest, "Invalid recipient email address")
	}

	mailer := notify.NewMailer(notify.MailerOptionsFromSettings(c.Context(), s.store))
	if !mailer.Configured() {
		return SendError(c, fiber.StatusBadRequest, "SMTP is not configured. Please configure smtp_host, smtp_port, and smtp_from in settings.")
	}

	auditTarget(c, audit.SettingTestTarget("email"))
	auditDetail(c, "kind", "email")

	send := mailer.Send
	if r := requestReservation(c); r != nil {
		if err := r.Seal(c.Context(), s.store); err != nil {
			return sendIdempotencyError(c, err)
		}
		send = mailer.SendClassified
	}
	if err := send(sendContext(c), recipientEmail, alerts.TestEmail()); err != nil {
		if failure, ok := errors.AsType[*notify.SendError](err); ok {
			if failure.Class == notify.SendUnknown {
				return core.ErrIdempotencyUnknown
			}
			err = failure.Err
		}
		s.log.Error("failed to send test email", "error", err, "recipient", recipientEmail, "user", user.Email)
		return SendError(c, fiber.StatusBadGateway, fmt.Sprintf("Failed to send test email: %v", err))
	}

	s.log.Info("test email sent successfully", "recipient", recipientEmail, "user", user.Email)
	return SendSuccess(c, fiber.StatusOK, fiber.Map{
		"message":   "Test email sent successfully",
		"recipient": recipientEmail,
	})
}
