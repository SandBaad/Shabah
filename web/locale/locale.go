package locale

import (
	"embed"
	"io/fs"
	"strings"

	"github.com/alireza0/x-ui/logger"

	"github.com/gin-gonic/gin"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/pelletier/go-toml/v2"
	"golang.org/x/text/language"
)

var (
	i18nBundle   *i18n.Bundle
	langMatcher  language.Matcher
	LocalizerBot *i18n.Localizer
)

type I18nType string

const (
	Bot I18nType = "bot"
	Web I18nType = "web"
)

type SettingService interface {
	GetTgLang() (string, error)
}

func InitLocalizer(i18nFS embed.FS, settingService SettingService) error {
	// set default bundle to english
	i18nBundle = i18n.NewBundle(language.MustParse("en-US"))
	i18nBundle.RegisterUnmarshalFunc("toml", toml.Unmarshal)

	// parse files
	if err := parseTranslationFiles(i18nFS, i18nBundle); err != nil {
		return err
	}
	langMatcher = language.NewMatcher(i18nBundle.LanguageTags())

	// setup bot locale
	if err := initTGBotLocalizer(settingService); err != nil {
		return err
	}

	return nil
}

func createTemplateData(params []string, separator ...string) map[string]interface{} {
	var sep string = "=="
	if len(separator) > 0 {
		sep = separator[0]
	}

	templateData := make(map[string]interface{})
	for _, param := range params {
		parts := strings.SplitN(param, sep, 2)
		templateData[parts[0]] = parts[1]
	}

	return templateData
}

func I18n(i18nType I18nType, key string, params ...string) string {
	if i18nType != Bot {
		logger.Errorf("Invalid type for I18n: %s", i18nType)
		return ""
	}
	return localize(LocalizerBot, key, params...)
}

// Languages lists the translations as the tags pages carry.
func Languages() []string {
	out := []string{}
	for _, t := range i18nBundle.LanguageTags() {
		out = append(out, t.String())
	}
	return out
}

// Translator returns the texts of one language.
func Translator(lang string) func(key string, params ...string) string {
	l := i18n.NewLocalizer(i18nBundle, lang)
	return func(key string, params ...string) string { return localize(l, key, params...) }
}

func localize(localizer *i18n.Localizer, key string, params ...string) string {
	templateData := createTemplateData(params)

	msg, err := localizer.Localize(&i18n.LocalizeConfig{
		MessageID:    key,
		TemplateData: templateData,
	})
	if err != nil {
		logger.Errorf("Failed to localize message: %v", err)
		return ""
	}

	return msg
}

func initTGBotLocalizer(settingService SettingService) error {
	botLang, err := settingService.GetTgLang()
	if err != nil {
		return err
	}

	LocalizerBot = i18n.NewLocalizer(i18nBundle, botLang)
	return nil
}

func LocalizerMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		var lang string

		if cookie, err := c.Request.Cookie("lang"); err == nil {
			lang = cookie.Value
		} else {
			lang = c.GetHeader("Accept-Language")
		}

		// each request has its own: two at the same time may differ in language
		text := Translator(lang)

		c.Set("lang", pageLang(lang))
		c.Set("I18n", func(i18nType I18nType, key string, params ...string) string {
			if i18nType == Web {
				return text(key, params...)
			}
			return I18n(i18nType, key, params...)
		})
		c.Next()
	}
}

// pageLang returns the translation a requested language gets, as the tag for
// the page's lang attribute, so screen readers read it in that language.
func pageLang(lang string) string {
	_, index := language.MatchStrings(langMatcher, lang)
	return i18nBundle.LanguageTags()[index].String()
}

func parseTranslationFiles(i18nFS embed.FS, i18nBundle *i18n.Bundle) error {
	err := fs.WalkDir(i18nFS, "translation",
		func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			if d.IsDir() {
				return nil
			}

			data, err := i18nFS.ReadFile(path)
			if err != nil {
				return err
			}

			_, err = i18nBundle.ParseMessageFileBytes(data, path)
			return err
		})
	if err != nil {
		return err
	}

	return nil
}
