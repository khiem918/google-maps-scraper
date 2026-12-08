package gmaps

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	thienQuangDataID = "0x31752f003c26ca2f:0x2b5d4dd7be7fd31f"
	thienQuangCid    = "3124739305474347807"
)

func loadFixture(t *testing.T, name string) []byte {
	t.Helper()

	raw, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)

	return raw
}

// search_menu_thienquang.html is a Google Search page (December 2026) before
// "See full menu" is clicked: only the menu highlights are rendered.
func TestParseSearchMenuHighlightsOnly(t *testing.T) {
	raw := loadFixture(t, "search_menu_thienquang.html")

	require.True(t, pageMatchesPlace(string(raw), thienQuangDataID, thienQuangCid))

	menu := parseSearchMenu(searchMenuDoc(t, raw))

	require.Empty(t, menu.Sections, "highlights are not the menu")
	require.Equal(t, []PopularDish{
		{Name: "thai hotpot 泰式火锅", Price: "₫180,000", EntityID: "/g/11vszm9m16"},
		{Name: "Trà Sữa Phomai", Price: "₫35,000", EntityID: "/g/11np_d0prh"},
		{Name: "bún huế hue beef noodle soup 顺化粉条", Price: "₫58,000", EntityID: "/g/11xnclrg4t"},
		{Name: "Món Ăn Sáng", Price: "₫68,000", EntityID: "/g/11p2kyn61r"},
	}, menu.PopularDishes)
	require.False(t, menu.IsEmpty())
}

// search_menu_thienquang_full.html holds the menu panel and highlights of a
// Google Search page (vi, December 2026) after "Xem toàn bộ thực đơn" was
// clicked, trimmed to the menu elements.
func TestParseSearchMenuFullMenu(t *testing.T) {
	menu := parseSearchMenu(searchMenuDoc(t, loadFixture(t, "search_menu_thienquang_full.html")))

	require.Len(t, menu.Sections, 1)

	section := menu.Sections[0]
	require.Equal(t, "CaRi Thuần Chay/CaRi Vegan ,strict vegetarian/纯素咖喱", section.Name)
	require.Len(t, section.Items, 12)

	first := section.Items[0]
	require.Equal(t, "Món Ăn Sáng", first.Name)
	require.Equal(t, "68.000 ₫", first.Price)
	require.Equal(t, "CaRi Thuần Chay/CaRi Vegan ,strict vegetarian/纯素咖喱", first.Description)
	require.Equal(t, []string{"Đồ ăn chay"}, first.Tags)
	require.Contains(t, first.Image, "https://")

	byName := map[string]MenuItem{}
	for _, item := range section.Items {
		require.NotEmpty(t, item.Price, item.Name)
		byName[item.Name] = item
	}

	require.Equal(t, MenuItem{Name: "Combo + Tráng Miệng", Price: "250.000 ₫", Image: byName["Combo + Tráng Miệng"].Image}, byName["Combo + Tráng Miệng"])
	require.Equal(t, []string{"Đồ ăn thuần chay", "Đồ ăn chay"}, byName["Hủ Tiếu Mì (Khô)/Dry Noodle Soup/干捞粉面"].Tags)
	require.Equal(t, "Phomai hoà quyện cùng trà sữa có thể thêm toping hoặc trân châu", byName["Trà Sữa Phomai"].Description)

	require.Len(t, menu.PopularDishes, 9)
	require.Equal(t, PopularDish{
		Name:     "thai hotpot 泰式火锅",
		Label:    "Được ưa chuộng",
		Price:    "180.000 ₫",
		Image:    menu.PopularDishes[0].Image,
		EntityID: "/g/11vszm9m16",
	}, menu.PopularDishes[0])
}

// offeringCard renders a highlights card of the results page.
func offeringCard(idx, cid, name string, leaves ...string) string {
	html := `<span data-offering-index="` + idx + `"><div data-cid="` + cid + `"><div>` +
		`<div><img src="data:image/gif;base64,R0lGOD"></div>` +
		`<div><div role="heading" aria-level="3"><span dir="ltr">` + name + `</span></div></div><div>`

	for _, leaf := range leaves {
		html += `<div><span dir="ltr">` + leaf + `</span></div>`
	}

	return html + `</div></div></div></span>`
}

// panelCard renders a highlights card of the "Thực đơn" panel: no heading.
func panelCard(cid, name, badge string) string {
	return `<div role="listitem"><div data-cid="` + cid + `" role="button"><div>` +
		`<div><img src="https://lh3.googleusercontent.com/dish"></div>` +
		`<div><div>` + name + `</div></div><div>` + badge + `</div></div></div></div>`
}

func TestParsePopularDishesMergesCarousels(t *testing.T) {
	raw := `<html><body>` +
		`<div data-offering-set-index="0">` +
		offeringCard("0", "/g/1", "Phở chay", "3 photos", "₫45,000") +
		offeringCard("1", "/g/2", "Cơm chiên", "1 ảnh") +
		`</div><div data-offering-set-index="0">` +
		panelCard("/g/1", "Phở chay", "Được ưa chuộng") +
		panelCard("/g/3", "Bún riêu", "") +
		`</div></body></html>`

	dishes := parseSearchMenu(searchMenuDoc(t, []byte(raw))).PopularDishes

	require.Equal(t, []PopularDish{
		{Name: "Phở chay", Label: "Được ưa chuộng", Price: "₫45,000", Image: "https://lh3.googleusercontent.com/dish", EntityID: "/g/1"},
		{Name: "Cơm chiên", EntityID: "/g/2"},
		{Name: "Bún riêu", Image: "https://lh3.googleusercontent.com/dish", EntityID: "/g/3"},
	}, dishes)
}

func TestLooksLikePrice(t *testing.T) {
	cases := map[string]bool{
		"₫180,000":  true,
		"55.000 ₫":  true,
		"$12.50":    true,
		"12 €":      true,
		"45.000đ":   true,
		"45.000 Đ":  true,
		"45k":       true,
		"50.000VND": true,
		"8 photos":  false,
		"1 photo":   false,
		"₫":         false,
		"Đặc biệt":  false,
	}

	for text, want := range cases {
		require.Equal(t, want, looksLikePrice(text), text)
	}
}

func TestLooksLikePhotoCount(t *testing.T) {
	cases := map[string]bool{
		"8 photos":      true,
		"1 photo":       true,
		"8 ảnh":         true,
		"₫35,000":       false,
		"Cơm chiên nấm": false,
		"2 người ăn no": false,
		"photos":        false,
		"12":            false,
	}

	for text, want := range cases {
		require.Equal(t, want, looksLikePhotoCount(text), text)
	}
}

func TestIsFullMenuButtonLabel(t *testing.T) {
	require.True(t, isFullMenuButtonLabel("See full menu"))
	require.True(t, isFullMenuButtonLabel(" Xem toàn bộ thực đơn "))
	require.False(t, isFullMenuButtonLabel("Menu"))
	require.False(t, isMenuButtonLabel("See full menu"))
}
