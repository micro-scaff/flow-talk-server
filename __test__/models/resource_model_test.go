package models_test

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"flow-talk/models"
)

func TestNormalizeAvatarBase64SizeLimit(t *testing.T) {
	t.Run("accepts exactly ten mebibytes", func(t *testing.T) {
		image := make([]byte, models.MaxAvatarBytes)
		copy(image, "\x89PNG\r\n\x1a\n")
		encoded := base64.StdEncoding.EncodeToString(image)

		if _, err := models.NormalizeAvatarBase64(encoded); err != nil {
			t.Fatalf("NormalizeAvatarBase64() error = %v", err)
		}
	})

	t.Run("rejects content over ten mebibytes", func(t *testing.T) {
		encoded := base64.StdEncoding.EncodeToString(make([]byte, models.MaxAvatarBytes+1))

		_, err := models.NormalizeAvatarBase64("data:image/png;base64," + encoded)
		if !errors.Is(err, models.ErrAvatarTooLarge) {
			t.Fatalf("NormalizeAvatarBase64() error = %v, want ErrAvatarTooLarge", err)
		}
	})

	t.Run("still rejects invalid base64", func(t *testing.T) {
		_, err := models.NormalizeAvatarBase64(strings.Repeat("!", 32))
		if !errors.Is(err, models.ErrInvalidAvatarBase64) {
			t.Fatalf("NormalizeAvatarBase64() error = %v, want ErrInvalidAvatarBase64", err)
		}
	})

	t.Run("rejects non-image bytes with an image label", func(t *testing.T) {
		value := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("not an image"))
		_, err := models.NormalizeAvatarBase64(value)
		if !errors.Is(err, models.ErrInvalidAvatarBase64) {
			t.Fatalf("NormalizeAvatarBase64() error = %v, want ErrInvalidAvatarBase64", err)
		}
	})
}
