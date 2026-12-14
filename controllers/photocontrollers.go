package controllers

import (
	"encoding/json"
	"fmt"
	"io"
	"main/database"
	"main/entity"
	"main/middleware"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
)

var allowedPhotoExt = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".gif":  true,
	".webp": true,
}

// hydrateCompetitionPhotos fills UploaderName and CompetitionName for a slice.
func hydrateCompetitionPhotos(photos []entity.CompetitionPhoto) {
	if len(photos) == 0 {
		return
	}
	userIDs := map[uint]bool{}
	compIDs := map[uint]bool{}
	for _, p := range photos {
		userIDs[p.UploadedByID] = true
		compIDs[p.CompetitionID] = true
	}
	userIDList := make([]uint, 0, len(userIDs))
	for id := range userIDs {
		userIDList = append(userIDList, id)
	}
	compIDList := make([]uint, 0, len(compIDs))
	for id := range compIDs {
		compIDList = append(compIDList, id)
	}
	var users []entity.User
	database.Connector.Where("id IN (?)", userIDList).Find(&users)
	nameByUser := map[uint]string{}
	for _, u := range users {
		nameByUser[u.ID] = u.Name
	}
	var comps []entity.Competition
	database.Connector.Where("id IN (?)", compIDList).Find(&comps)
	nameByComp := map[uint]string{}
	dateByComp := map[uint]string{}
	for _, c := range comps {
		nameByComp[c.ID] = c.Name
		dateByComp[c.ID] = c.Date
	}
	for i := range photos {
		photos[i].UploaderName = nameByUser[photos[i].UploadedByID]
		photos[i].CompetitionName = nameByComp[photos[i].CompetitionID]
		photos[i].CompetitionDate = dateByComp[photos[i].CompetitionID]
	}
}

// competitionStartDate returns the sortable start of a competition's date
// string. A date is "2026-12-05" or, for a multi-day event, "2026-11-14 -
// 2026-11-15"; the first 10 characters are the start day either way.
func competitionStartDate(date string) string {
	if len(date) > 10 {
		return date[:10]
	}
	return date
}

// sortPhotosByCompetitionDate orders photos newest competition first, so a
// photo's place in a slideshow follows the event it belongs to and not when it
// was uploaded or last edited (cropping uploads a fresh copy, which would
// otherwise jump to the front).
//
// Within one start day an event's photos stay together, ordered by event name,
// and inside an event the incoming order is kept (callers pass newest upload
// first). The sort is stable for that reason. Photos whose competition has no
// date sort last. Call after hydrateCompetitionPhotos.
//
// The slideshow client applies the same ordering to photos it polls in later;
// keep src/utils/photoOrder.js in step with this.
func sortPhotosByCompetitionDate(photos []entity.CompetitionPhoto) {
	sort.SliceStable(photos, func(i, j int) bool {
		a, b := photos[i], photos[j]
		da, db := competitionStartDate(a.CompetitionDate), competitionStartDate(b.CompetitionDate)
		if da != db {
			return da > db
		}
		if da != "" && a.CompetitionName != b.CompetitionName {
			return a.CompetitionName < b.CompetitionName
		}
		return false
	})
}

// UploadCompetitionPhoto handles POST /user/competitions/{id}/photos
func UploadCompetitionPhoto(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	competitionID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid competition ID"}`, http.StatusBadRequest)
		return
	}

	var competition entity.Competition
	if database.Connector.First(&competition, competitionID).RecordNotFound() {
		http.Error(w, `{"error":"Competition not found"}`, http.StatusNotFound)
		return
	}

	var uploader entity.User
	database.Connector.First(&uploader, userID)

	// Students may only upload to their own competitions or to competitions in their club.
	if role == "student" {
		ownsCompetition := competition.UserID == userID
		sameClub := competition.ClubID != nil && uploader.ClubID != nil && *competition.ClubID == *uploader.ClubID && uploader.ClubStatus == "approved"
		if !ownsCompetition && !sameClub {
			http.Error(w, `{"error":"Not authorized to upload to this competition"}`, http.StatusForbidden)
			return
		}
	}

	if err := r.ParseMultipartForm(10 << 20); err != nil {
		http.Error(w, `{"error":"Failed to parse upload"}`, http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("photo")
	if err != nil {
		http.Error(w, `{"error":"No photo file provided"}`, http.StatusBadRequest)
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !allowedPhotoExt[ext] {
		http.Error(w, `{"error":"Only jpg, png, gif, webp files are allowed"}`, http.StatusBadRequest)
		return
	}

	uploadDir := "/app/uploads"
	os.MkdirAll(uploadDir, 0755)

	filename := fmt.Sprintf("competition_%d_%d_%d%s", competition.ID, userID, time.Now().UnixNano(), ext)
	filePath := filepath.Join(uploadDir, filename)

	dst, err := os.Create(filePath)
	if err != nil {
		http.Error(w, `{"error":"Failed to save file"}`, http.StatusInternalServerError)
		return
	}
	defer dst.Close()

	if _, err := io.Copy(dst, file); err != nil {
		http.Error(w, `{"error":"Failed to save file"}`, http.StatusInternalServerError)
		return
	}

	status := "pending"
	var approvedAt *time.Time
	var approvedBy *uint
	if role == "coach" || role == "admin" {
		status = "approved"
		now := time.Now()
		approvedAt = &now
		uid := userID
		approvedBy = &uid
	}

	photo := entity.CompetitionPhoto{
		CompetitionID: competition.ID,
		ClubID:        competition.ClubID,
		UploadedByID:  userID,
		URL:           "/uploads/" + filename,
		Status:        status,
		CreatedAt:     time.Now(),
		ApprovedAt:    approvedAt,
		ApprovedByID:  approvedBy,
	}
	if err := database.Connector.Create(&photo).Error; err != nil {
		os.Remove(filePath)
		http.Error(w, `{"error":"Failed to record photo"}`, http.StatusInternalServerError)
		return
	}

	photo.UploaderName = uploader.Name
	photo.CompetitionName = competition.Name

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(photo)
}

// ListClubEventPhotos handles GET /user/club-event-photos?name=X&date=Y
// Returns photos for ALL competition rows in the requester's club matching the event (name, date).
// Students see approved + their own pending; coach/admin see everything.
func ListClubEventPhotos(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	name := r.URL.Query().Get("name")
	date := r.URL.Query().Get("date")
	if name == "" || date == "" {
		http.Error(w, `{"error":"name and date are required"}`, http.StatusBadRequest)
		return
	}

	var user entity.User
	database.Connector.First(&user, userID)
	if user.ClubID == nil {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
		return
	}

	var compIDs []uint
	database.Connector.Model(&entity.Competition{}).
		Where("name = ? AND date = ? AND club_id = ?", name, date, *user.ClubID).
		Pluck("id", &compIDs)
	if len(compIDs) == 0 {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("[]"))
		return
	}

	var photos []entity.CompetitionPhoto
	q := database.Connector.Where("competition_id IN (?)", compIDs)
	if role == "student" {
		q = q.Where("status = ? OR uploaded_by_id = ?", "approved", userID)
	}
	q.Order("created_at DESC").Find(&photos)
	hydrateCompetitionPhotos(photos)
	if photos == nil {
		photos = []entity.CompetitionPhoto{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(photos)
}

// UploadClubEventPhoto handles POST /user/club-event-photos?name=X&date=Y
// Attaches the photo to ANY competition row matching (name, date, club_id). Coach/admin auto-approved.
func UploadClubEventPhoto(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	name := r.URL.Query().Get("name")
	date := r.URL.Query().Get("date")
	if name == "" || date == "" {
		http.Error(w, `{"error":"name and date are required"}`, http.StatusBadRequest)
		return
	}

	var uploader entity.User
	database.Connector.First(&uploader, userID)
	if uploader.ClubID == nil {
		http.Error(w, `{"error":"You are not in a club"}`, http.StatusForbidden)
		return
	}

	var anchor entity.Competition
	if database.Connector.
		Where("name = ? AND date = ? AND club_id = ?", name, date, *uploader.ClubID).
		First(&anchor).RecordNotFound() {
		http.Error(w, `{"error":"Event not found in your club"}`, http.StatusNotFound)
		return
	}

	if err := r.ParseMultipartForm(10 << 20); err != nil {
		http.Error(w, `{"error":"Failed to parse upload"}`, http.StatusBadRequest)
		return
	}
	file, header, err := r.FormFile("photo")
	if err != nil {
		http.Error(w, `{"error":"No photo file provided"}`, http.StatusBadRequest)
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !allowedPhotoExt[ext] {
		http.Error(w, `{"error":"Only jpg, png, gif, webp files are allowed"}`, http.StatusBadRequest)
		return
	}

	uploadDir := "/app/uploads"
	os.MkdirAll(uploadDir, 0755)
	filename := fmt.Sprintf("competition_%d_%d_%d%s", anchor.ID, userID, time.Now().UnixNano(), ext)
	filePath := filepath.Join(uploadDir, filename)

	dst, err := os.Create(filePath)
	if err != nil {
		http.Error(w, `{"error":"Failed to save file"}`, http.StatusInternalServerError)
		return
	}
	defer dst.Close()
	if _, err := io.Copy(dst, file); err != nil {
		http.Error(w, `{"error":"Failed to save file"}`, http.StatusInternalServerError)
		return
	}

	status := "pending"
	var approvedAt *time.Time
	var approvedBy *uint
	if role == "coach" || role == "admin" {
		status = "approved"
		now := time.Now()
		approvedAt = &now
		uid := userID
		approvedBy = &uid
	}

	photo := entity.CompetitionPhoto{
		CompetitionID: anchor.ID,
		ClubID:        anchor.ClubID,
		UploadedByID:  userID,
		URL:           "/uploads/" + filename,
		Status:        status,
		CreatedAt:     time.Now(),
		ApprovedAt:    approvedAt,
		ApprovedByID:  approvedBy,
	}
	if err := database.Connector.Create(&photo).Error; err != nil {
		os.Remove(filePath)
		http.Error(w, `{"error":"Failed to record photo"}`, http.StatusInternalServerError)
		return
	}

	photo.UploaderName = uploader.Name
	photo.CompetitionName = anchor.Name

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(photo)
}

// ListCompetitionPhotos handles GET /user/competitions/{id}/photos
// Returns all photos for the competition (approved + own pending) visible to the requester.
func ListCompetitionPhotos(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	competitionID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid competition ID"}`, http.StatusBadRequest)
		return
	}

	var photos []entity.CompetitionPhoto
	q := database.Connector.Where("competition_id = ?", competitionID)
	if role == "student" {
		// Students see approved + their own pending uploads.
		q = q.Where("status = ? OR uploaded_by_id = ?", "approved", userID)
	}
	q.Order("created_at DESC").Find(&photos)
	hydrateCompetitionPhotos(photos)

	if photos == nil {
		photos = []entity.CompetitionPhoto{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(photos)
}

// ListPendingPhotos handles GET /coach/photos/pending
func ListPendingPhotos(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var photos []entity.CompetitionPhoto
	q := database.Connector.Where("status = ?", "pending")
	if role != "admin" {
		clubID := getCoachClubID(userID)
		if clubID == nil {
			http.Error(w, `{"error":"Coach is not associated with an approved club"}`, http.StatusForbidden)
			return
		}
		q = q.Where("club_id = ?", *clubID)
	} else if id, ok := adminClubFilter(r); ok {
		q = q.Where("club_id = ?", id)
	}
	q.Order("created_at DESC").Find(&photos)
	hydrateCompetitionPhotos(photos)

	if photos == nil {
		photos = []entity.CompetitionPhoto{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(photos)
}

// ApprovePhoto handles PUT /coach/photos/{id}/approve
func ApprovePhoto(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	photoID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid photo ID"}`, http.StatusBadRequest)
		return
	}

	var photo entity.CompetitionPhoto
	if database.Connector.First(&photo, photoID).RecordNotFound() {
		http.Error(w, `{"error":"Photo not found"}`, http.StatusNotFound)
		return
	}

	if role != "admin" {
		clubID := getCoachClubID(userID)
		if clubID == nil || photo.ClubID == nil || *clubID != *photo.ClubID {
			http.Error(w, `{"error":"Not authorized"}`, http.StatusForbidden)
			return
		}
	}

	now := time.Now()
	uid := userID
	database.Connector.Model(&photo).Updates(map[string]interface{}{
		"status":         "approved",
		"approved_at":    &now,
		"approved_by_id": &uid,
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "approved"})
}

// CoachDeletePhoto handles DELETE /coach/photos/{id} (rejects pending or removes approved)
func CoachDeletePhoto(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	photoID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid photo ID"}`, http.StatusBadRequest)
		return
	}

	var photo entity.CompetitionPhoto
	if database.Connector.First(&photo, photoID).RecordNotFound() {
		http.Error(w, `{"error":"Photo not found"}`, http.StatusNotFound)
		return
	}

	if role != "admin" {
		clubID := getCoachClubID(userID)
		if clubID == nil || photo.ClubID == nil || *clubID != *photo.ClubID {
			http.Error(w, `{"error":"Not authorized"}`, http.StatusForbidden)
			return
		}
	}

	deletePhotoFile(photo.URL)
	database.Connector.Delete(&photo)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

// UserDeletePhoto handles DELETE /user/photos/{id} — uploader removes their own.
func UserDeletePhoto(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	photoID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid photo ID"}`, http.StatusBadRequest)
		return
	}

	var photo entity.CompetitionPhoto
	if database.Connector.First(&photo, photoID).RecordNotFound() {
		http.Error(w, `{"error":"Photo not found"}`, http.StatusNotFound)
		return
	}

	if photo.UploadedByID != userID {
		http.Error(w, `{"error":"Not authorized"}`, http.StatusForbidden)
		return
	}

	deletePhotoFile(photo.URL)
	database.Connector.Delete(&photo)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

// PublicTVShowPhotos handles GET /public/tvshow/{token}/photos[?since_id=N]
// No auth required. Token identifies the club. Returns approved photos, newest
// competition first (see sortPhotosByCompetitionDate).
func PublicTVShowPhotos(w http.ResponseWriter, r *http.Request) {
	token := mux.Vars(r)["token"]
	if token == "" {
		http.Error(w, `{"error":"Invalid token"}`, http.StatusBadRequest)
		return
	}

	// A club that hasn't been approved yet has no public page, so its link
	// answers like one that doesn't exist.
	var club entity.Club
	if database.Connector.Where("tv_token = ? AND status = ?", token, entity.ClubStatusApproved).First(&club).RecordNotFound() {
		http.Error(w, `{"error":"Unknown TV"}`, http.StatusNotFound)
		return
	}

	q := database.Connector.
		Where("status = ?", "approved").
		Where("club_id = ?", club.ID)

	if sinceStr := r.URL.Query().Get("since_id"); sinceStr != "" {
		if since, err := strconv.ParseUint(sinceStr, 10, 64); err == nil {
			q = q.Where("id > ?", since)
		}
	}

	var photos []entity.CompetitionPhoto
	q.Order("created_at DESC, id DESC").Find(&photos)
	hydrateCompetitionPhotos(photos)
	sortPhotosByCompetitionDate(photos)

	if photos == nil {
		photos = []entity.CompetitionPhoto{}
	}

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(photos)
}

// deletePhotoFile removes the file at /app/uploads matching the stored URL.
func deletePhotoFile(url string) {
	if !strings.HasPrefix(url, "/uploads/") {
		return
	}
	name := strings.TrimPrefix(url, "/uploads/")
	// Defensive: refuse paths that try to escape the uploads dir.
	if strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return
	}
	os.Remove(filepath.Join("/app/uploads", name))
}
