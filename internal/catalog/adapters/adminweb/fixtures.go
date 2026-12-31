package adminweb

import "github.com/akarso/vod/internal/platform/admin"

// CheckFixtures are view-models for admin.Renderer.Check: every branch of the
// title pages (errors, conflict, images, published) is rendered at startup.
func CheckFixtures() map[string]any {
	base := admin.Base{Title: "check", SiteName: "VOD", Locale: "pl", User: "check@example.pl", Nav: []admin.NavItem{{Label: "Pulpit", URL: "/admin/", Active: true}}}
	return map[string]any{
		"titles": listVM{Base: base, Flash: "ok", Titles: []listRow{
			{ID: "1", Name: "Wesele", Slug: "wesele", Year: 2019, Published: true, Updated: "2026-12-22 12:00"},
			{ID: "2", Name: "Szkic", Slug: "szkic"},
		}},
		"title_edit": editVM{
			Base: base, ID: "1", Version: 3, Flash: "ok", Conflict: true,
			Errors: []fieldError{{ID: "slug", Message: "x"}}, Slug: "wesele", SlugLocked: true, Year: "2019", DurationMin: "120",
			FieldErr:  map[string]string{"slug": "x", "year": "x", "duration_min": "x"},
			Locales:   []localeVM{{Code: "pl", Label: "Polski", Name: "Wesele", Synopsis: "Opis", NameErr: "x", SynopsisErr: "x"}},
			Published: true, Free: true, NoAccounts: true, PublicURL: "/catalog/wesele", ImagesEnabled: true, ImageError: "x",
			Entered: map[string]string{"slug": "x", "year": "x", "duration_min": "x", "name.pl": "x", "synopsis.pl": "x"},
			Recording: &RecordingVM{Enabled: true, Has: true, Name: "Wesele.MOV", Size: "4,5 GB", UploadedAt: "2026-12-22 12:00", Accept: ".mp4", ChunkBytes: 1 << 20,
				Status: "failed", ErrorCode: "hdr", ErrorDetail: "x", UploadOther: true, EncoderDown: true, PlayingSince: "20.12.2026",
				RepackFailed: true, WarnNoSubtitles: "live", SubtitleLangs: []string{"pl"}, SubtitleError: "x",
				Subtitles: []SubtitlesVM{{AssetID: "a1", CanCopy: true}, {AssetID: "a0", Playing: true, List: []SubtitleVM{{Lang: "pl", Cues: 2, UpdatedAt: "2026-12-28 10:00"}}}}},
			Images: []imageVM{{Path: "titles/wesele/a.jpg", URL: "/media/titles/wesele/a.jpg", First: true}, {Path: "b.jpg", URL: "/media/b.jpg"}},
		},
	}
}
