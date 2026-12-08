package gmaps

import (
	"strings"
	"sync/atomic"
	"unicode"

	"github.com/PuerkitoBio/goquery"
)

const googleSearchURL = "https://www.google.com/search"

// menuButtonLabels are the knowledge-panel button texts that open the menu
// panel, compared case-insensitively after trimming.
var menuButtonLabels = []string{"menu", "thực đơn", "menü", "carta", "cardápio", "メニュー", "메뉴", "菜单", "菜單"}

// SearchMenu is the data parsed from the Google Search menu panel.
type SearchMenu struct {
	Sections      []MenuSection
	PopularDishes []PopularDish
	Photos        MenuPhotos
}

// IsEmpty reports whether nothing was parsed from the menu panel.
func (m *SearchMenu) IsEmpty() bool {
	return len(m.Sections) == 0 && len(m.PopularDishes) == 0 && m.Photos.Count == 0
}

// buildMenuSearchQuery returns the Google Search query used to surface the
// knowledge panel of a place, or "" when the entry lacks a title.
func buildMenuSearchQuery(entry *Entry) string {
	if entry == nil || strings.TrimSpace(entry.Title) == "" {
		return ""
	}

	return strings.TrimSpace(entry.Title + " " + entry.Address)
}

// fullMenuButtonLabels are the texts of the button below the menu highlights
// that loads the full menu, compared case-insensitively after trimming.
var fullMenuButtonLabels = []string{
	"see full menu", "view full menu", "full menu",
	"xem toàn bộ thực đơn", "xem thực đơn đầy đủ", "xem toàn bộ menu", "xem menu đầy đủ", "xem đầy đủ thực đơn",
}

// isMenuButtonLabel reports whether text is one of menuButtonLabels.
func isMenuButtonLabel(text string) bool {
	return matchesLabel(text, menuButtonLabels)
}

// isFullMenuButtonLabel reports whether text is one of fullMenuButtonLabels.
func isFullMenuButtonLabel(text string) bool {
	return matchesLabel(text, fullMenuButtonLabels)
}

func matchesLabel(text string, labels []string) bool {
	text = cleanMenuText(text)

	for _, label := range labels {
		if strings.EqualFold(text, label) {
			return true
		}
	}

	return false
}

// pageMatchesPlace reports whether the search result page belongs to the
// place, using the knowledge panel feature id (data_id) or ludocid (cid).
func pageMatchesPlace(html, dataID, cid string) bool {
	if dataID != "" && strings.Contains(html, `data-feature-id="`+dataID+`"`) {
		return true
	}

	if cid != "" && (containsNumber(html, "ludocid="+cid) || containsNumber(html, `ludocid=`+cid)) {
		return true
	}

	return false
}

// containsNumber reports whether s contains needle, which ends in a number,
// without further digits right after it (so cid 1 does not match cid 10).
func containsNumber(s, needle string) bool {
	for {
		idx := strings.Index(s, needle)
		if idx < 0 {
			return false
		}

		end := idx + len(needle)
		if end == len(s) || s[end] < '0' || s[end] > '9' {
			return true
		}

		s = s[end:]
	}
}

// isSearchBlocked reports whether Google answered with a captcha / unusual
// traffic page instead of results. A page showing a knowledge panel holds
// results, so its text (e.g. a review mentioning "unusual traffic") is ignored.
func isSearchBlocked(pageURL, html string) bool {
	if strings.Contains(pageURL, "/sorry/") {
		return true
	}

	if hasKnowledgePanel(html) {
		return false
	}

	return strings.Contains(html, `id="captcha-form"`) ||
		strings.Contains(html, "unusual traffic")
}

// parseSearchMenu extracts the menu panel from a Google Search result page.
func parseSearchMenu(doc *goquery.Document) SearchMenu {
	return SearchMenu{
		Sections:      parseMenuSections(doc),
		PopularDishes: parsePopularDishes(doc),
		Photos:        parseMenuPhotos(doc),
	}
}

// parseMenuSections returns the full menu: one MenuSection per menu tab. Each
// tab is a role=group labelled by its heading and holding data-menu-item-id
// items. Google renders it in the "Thực đơn" / "Menu" panel that the "See
// full menu" button opens; the highlights above it are popular dishes.
func parseMenuSections(doc *goquery.Document) []MenuSection {
	var sections []MenuSection

	seen := map[string]bool{}

	doc.Find("[role=group][aria-labelledby]").Each(func(_ int, group *goquery.Selection) {
		items := group.Find("[data-menu-item-id]")
		if items.Length() == 0 {
			return
		}

		id := group.AttrOr("aria-labelledby", "")
		section := MenuSection{
			Name: cleanMenuText(group.Find("[id='" + id + "']").First().Text()),
		}

		items.Each(func(_ int, item *goquery.Selection) {
			// The panel can be rendered twice (e.g. once per opened view).
			key := section.Name + "|" + item.AttrOr("data-menu-item-id", "")
			if seen[key] {
				return
			}

			seen[key] = true

			if menuItem, ok := parseMenuItem(item); ok {
				section.Items = append(section.Items, menuItem)
			}
		})

		if len(section.Items) == 0 {
			return
		}

		sections = append(sections, section)
	})

	return sections
}

// parseMenuItem reads an item laid out as
// <item>[<photo/>]<content><row><name/><price/></row>[<description/>][<tags/>]</content></item>.
// The content is the first child holding text, since the photo comes first
// when there is one. Blocks with an icon are dietary tags ("Đồ ăn chay").
func parseMenuItem(item *goquery.Selection) (MenuItem, bool) {
	content := item.Children().FilterFunction(func(_ int, s *goquery.Selection) bool {
		return cleanMenuText(s.Text()) != ""
	}).First()

	row := content.Children().First()

	name := cleanMenuText(row.Children().First().Text())
	if name == "" {
		return MenuItem{}, false
	}

	menuItem := MenuItem{
		Name:  name,
		Price: cleanMenuText(row.Children().Eq(1).Text()),
	}

	// The dish photo sits outside the content; tag icons sit inside it.
	item.Children().NotSelection(content).Each(func(_ int, s *goquery.Selection) {
		if menuItem.Image != "" {
			return
		}

		img := s.Filter("img").AddSelection(s.Find("img")).First()
		menuItem.Image = imageURL(img)
	})

	var description []string

	content.Children().Slice(1, goquery.ToEnd).Each(func(_ int, block *goquery.Selection) {
		text := cleanMenuText(block.Text())
		if text == "" {
			return
		}

		if block.Find("img").Length() == 0 {
			description = append(description, text)

			return
		}

		block.Find("span").Each(func(_ int, s *goquery.Selection) {
			if tag := cleanMenuText(s.Text()); tag != "" && s.Children().Length() == 0 {
				menuItem.Tags = append(menuItem.Tags, tag)
			}
		})
	})

	menuItem.Description = strings.Join(description, " ")

	return menuItem, true
}

// offeringCardSelector matches one dish card of the "menu highlights"
// carousels ("Các món nổi bật").
const offeringCardSelector = "[data-offering-set-index] [data-cid]"

// parsePopularDishes reads the popular dishes: the "menu highlights" dish
// cards (with prices) and the legacy [role=listitem][data-cid] carousel.
// The same dish shown in several carousels is merged, keeping every field
// one of them has.
func parsePopularDishes(doc *goquery.Document) []PopularDish {
	var dishes []PopularDish

	index := map[string]int{}

	add := func(dish PopularDish) {
		if dish.Name == "" {
			return
		}

		key := dish.EntityID + "|" + dish.Name

		pos, ok := index[key]
		if !ok {
			index[key] = len(dishes)
			dishes = append(dishes, dish)

			return
		}

		existing := &dishes[pos]
		if existing.Label == "" {
			existing.Label = dish.Label
		}

		if existing.Price == "" {
			existing.Price = dish.Price
		}

		if existing.Image == "" {
			existing.Image = dish.Image
		}
	}

	doc.Find(offeringCardSelector).Each(func(_ int, card *goquery.Selection) {
		add(parseOfferingDish(card))
	})

	doc.Find("[role=listitem][data-cid]").Each(func(_ int, s *goquery.Selection) {
		wrap := s.Children().First()

		add(PopularDish{
			Name:     cleanMenuText(wrap.Children().Eq(1).Text()),
			Label:    cleanMenuText(wrap.Children().Eq(2).Text()),
			Image:    imageURL(s.Find("img").First()),
			EntityID: s.AttrOr("data-cid", ""),
		})
	})

	return dishes
}

// parseOfferingDish reads a highlights card: the name is the role=heading
// (or the first text),
// the price the leaf text that looks like one ("₫180,000", "45.000đ"), and
// other leaf texts but the photo count ("8 photos") form the label
// ("Được ưa chuộng").
func parseOfferingDish(card *goquery.Selection) PopularDish {
	dish := PopularDish{
		Name:     cleanMenuText(card.Find("[role=heading]").First().Text()),
		Image:    imageURL(card.Find("img").First()),
		EntityID: card.AttrOr("data-cid", ""),
	}

	var label []string

	card.Find("span, div").Each(func(_ int, s *goquery.Selection) {
		if s.Children().Length() > 0 || s.Closest("[role=heading]").Length() > 0 {
			return
		}

		text := cleanMenuText(s.Text())

		switch {
		case text == "":
		case dish.Price == "" && looksLikePrice(text):
			dish.Price = text
		case !looksLikePhotoCount(text) && !looksLikePrice(text):
			label = append(label, text)
		}
	})

	// Cards of the "Thực đơn" panel have no heading: the name is the first text.
	if dish.Name == "" && len(label) > 0 {
		dish.Name, label = label[0], label[1:]
	}

	dish.Label = strings.Join(label, " ")

	return dish
}

// looksLikePrice reports whether text holds a digit and either a currency
// symbol (₫, $, €, ₩, ¥…) or ends with a dong suffix ("45.000đ", "45k").
func looksLikePrice(text string) bool {
	if !strings.ContainsFunc(text, unicode.IsDigit) {
		return false
	}

	if strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Sc, r) }) {
		return true
	}

	lower := strings.ToLower(text)

	for _, suffix := range []string{"vnđ", "vnd", "đ", "k"} {
		rest, ok := strings.CutSuffix(lower, suffix)
		if !ok {
			continue
		}

		rest = strings.TrimSpace(rest)
		if rest != "" && unicode.IsDigit(rune(rest[len(rest)-1])) {
			return true
		}
	}

	return false
}

// looksLikePhotoCount reports whether text is a photo count such as
// "8 photos", "1 photo" or "8 ảnh": a number followed by one word.
func looksLikePhotoCount(text string) bool {
	num, word, ok := strings.Cut(text, " ")
	if !ok || num == "" || word == "" || strings.Contains(word, " ") {
		return false
	}

	for _, r := range num {
		if !unicode.IsDigit(r) {
			return false
		}
	}

	return true
}

// parseMenuPhotos reads the menu photo carousel. Its slides are anchors, which
// distinguishes them from the popular dishes carousel.
func parseMenuPhotos(doc *goquery.Document) MenuPhotos {
	var photos MenuPhotos

	doc.Find("a[role=listitem] img").Each(func(_ int, img *goquery.Selection) {
		photos.Count++

		if u := imageURL(img); u != "" {
			photos.Images = append(photos.Images, u)
		}
	})

	return photos
}

// imageURL returns the http(s) URL of an image, preferring src over the
// lazy-loaded data-src, or "" when only inline data is present.
func imageURL(img *goquery.Selection) string {
	for _, attr := range []string{"src", "data-src"} {
		if v := img.AttrOr(attr, ""); strings.HasPrefix(v, "http") {
			return v
		}
	}

	return ""
}

// cleanMenuText replaces non-breaking spaces and collapses whitespace.
func cleanMenuText(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, " ", " ")), " ")
}

// hasKnowledgePanel reports whether a Google Search page shows a place
// knowledge panel. Rate-limited sessions get a degraded results page without
// it, which is not a captcha and must be detected separately.
func hasKnowledgePanel(html string) bool {
	return strings.Contains(html, `data-feature-id="`)
}

// MenuBreaker disables menu extraction for the rest of a run when Google
// Search keeps refusing it: either captcha pages (blocked) or degraded result
// pages without a knowledge panel (no panel), each counted as a consecutive
// streak with its own threshold. A nil *MenuBreaker always allows.
type MenuBreaker struct {
	blockedThreshold int32
	noPanelThreshold int32
	blockedStreak    atomic.Int32
	noPanelStreak    atomic.Int32
	tripped          atomic.Bool
}

// NewMenuBreaker returns a breaker that trips after blockedThreshold
// consecutive captcha pages or noPanelThreshold consecutive pages without a
// knowledge panel. Thresholds below 1 are treated as 1.
func NewMenuBreaker(blockedThreshold, noPanelThreshold int) *MenuBreaker {
	return &MenuBreaker{
		blockedThreshold: clampThreshold(blockedThreshold),
		noPanelThreshold: clampThreshold(noPanelThreshold),
	}
}

func clampThreshold(threshold int) int32 {
	const maxThreshold = 1 << 30

	return int32(min(max(threshold, 1), maxThreshold))
}

// Allow reports whether menu extraction is still enabled.
func (b *MenuBreaker) Allow() bool {
	return b == nil || !b.tripped.Load()
}

// RecordOK resets both streaks. Call it only when a knowledge panel was seen.
func (b *MenuBreaker) RecordOK() {
	if b != nil {
		b.blockedStreak.Store(0)
		b.noPanelStreak.Store(0)
	}
}

// RecordBlocked counts a captcha page and returns true only on the call that
// trips the breaker.
func (b *MenuBreaker) RecordBlocked() bool {
	if b == nil {
		return false
	}

	return b.record(&b.blockedStreak, b.blockedThreshold)
}

// RecordNoPanel counts a results page without a knowledge panel and returns
// true only on the call that trips the breaker.
func (b *MenuBreaker) RecordNoPanel() bool {
	if b == nil {
		return false
	}

	return b.record(&b.noPanelStreak, b.noPanelThreshold)
}

func (b *MenuBreaker) record(streak *atomic.Int32, threshold int32) bool {
	if streak.Add(1) >= threshold {
		return b.tripped.CompareAndSwap(false, true)
	}

	return false
}
