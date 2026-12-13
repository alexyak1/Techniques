package controllers

import (
	"main/entity"
	"testing"

	"github.com/stretchr/testify/require"
)

// photo builds a hydrated photo. Tests list photos newest upload first, the
// order the queries return them in, so id 1 is the most recent upload.
func photo(id uint, name, date string) entity.CompetitionPhoto {
	return entity.CompetitionPhoto{ID: id, CompetitionName: name, CompetitionDate: date}
}

func ids(photos []entity.CompetitionPhoto) []uint {
	out := make([]uint, len(photos))
	for i, p := range photos {
		out[i] = p.ID
	}
	return out
}

func TestSortPhotosByCompetitionDate_NewestCompetitionFirst(t *testing.T) {
	// Photo 1 is the freshest upload (say, a crop of an old photo) but belongs
	// to the oldest competition, so it must not lead the list.
	photos := []entity.CompetitionPhoto{
		photo(1, "Spring Cup", "2026-03-01"),
		photo(2, "Autumn Open", "2026-10-12"),
		photo(3, "Winter Games", "2026-12-05"),
	}
	sortPhotosByCompetitionDate(photos)
	require.Equal(t, []uint{3, 2, 1}, ids(photos))
}

func TestSortPhotosByCompetitionDate_MultiDayUsesStartDate(t *testing.T) {
	photos := []entity.CompetitionPhoto{
		photo(1, "Single day", "2026-11-15"),
		photo(2, "Weekend camp", "2026-11-14 - 2026-11-16"),
		photo(3, "Later single", "2026-11-20"),
	}
	sortPhotosByCompetitionDate(photos)
	// 11-14 start is older than the 11-15 single day despite ending later.
	require.Equal(t, []uint{3, 1, 2}, ids(photos))
}

func TestSortPhotosByCompetitionDate_SameDayEventsStayTogether(t *testing.T) {
	// Two events on one day, uploads interleaved. Each event's photos must be
	// contiguous, and keep their newest-upload-first order inside the event.
	photos := []entity.CompetitionPhoto{
		photo(1, "Beta Cup", "2026-11-14"),
		photo(2, "Alpha Cup", "2026-11-14"),
		photo(3, "Beta Cup", "2026-11-14"),
		photo(4, "Alpha Cup", "2026-11-14"),
	}
	sortPhotosByCompetitionDate(photos)
	require.Equal(t, []uint{2, 4, 1, 3}, ids(photos))
}

func TestSortPhotosByCompetitionDate_KeepsUploadOrderWithinEvent(t *testing.T) {
	photos := []entity.CompetitionPhoto{
		photo(1, "Cup", "2026-11-14"),
		photo(2, "Cup", "2026-11-14"),
		photo(3, "Cup", "2026-11-14"),
	}
	sortPhotosByCompetitionDate(photos)
	require.Equal(t, []uint{1, 2, 3}, ids(photos))
}

func TestSortPhotosByCompetitionDate_UndatedLast(t *testing.T) {
	photos := []entity.CompetitionPhoto{
		photo(1, "", ""),
		photo(2, "Cup", "2025-01-01"),
	}
	sortPhotosByCompetitionDate(photos)
	require.Equal(t, []uint{2, 1}, ids(photos))
}

func TestSortPhotosByCompetitionDate_Empty(t *testing.T) {
	var none []entity.CompetitionPhoto
	sortPhotosByCompetitionDate(none)
	require.Empty(t, none)
}
