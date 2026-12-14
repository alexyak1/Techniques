package controllers

import (
	"encoding/json"
	"fmt"
	"io"
	"main/database"
	"main/email"
	"main/entity"
	"main/middleware"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/mux"
)

func GetAllClubsForUser(w http.ResponseWriter, r *http.Request) {
	writeApprovedClubs(w)
}

func UserJoinClub(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	if middleware.GetUserRoleFromContext(r) == "admin" {
		http.Error(w, `{"error":"Admins run JudoQuiz and don't belong to a club"}`, http.StatusForbidden)
		return
	}

	var req struct {
		ClubID uint `json:"club_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if !clubIsApproved(req.ClubID) {
		http.Error(w, `{"error":"Club not found"}`, http.StatusNotFound)
		return
	}

	database.Connector.Model(&entity.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"club_id":     req.ClubID,
		"club_status": "pending",
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "pending"})
}

func GetMyClubCoaches(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var user entity.User
	database.Connector.First(&user, userID)

	var coaches []entity.User
	if user.ClubID != nil {
		database.Connector.Where("club_id = ? AND club_status = ? AND (role = ? OR role = ?)", *user.ClubID, "approved", "coach", "admin").Find(&coaches)
	}
	if coaches == nil {
		coaches = []entity.User{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(coaches)
}

func GetMyClubStats(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	var usr entity.User
	database.Connector.First(&usr, userID)

	dateFrom := r.URL.Query().Get("from")
	dateTo := r.URL.Query().Get("to")

	var stats ClubStats
	if usr.ClubID == nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(stats)
		return
	}

	query := "SELECT * FROM competitions WHERE club_id = ?"
	args := []interface{}{*usr.ClubID}
	if dateFrom != "" {
		query += " AND date >= ?"
		args = append(args, dateFrom)
	}
	if dateTo != "" {
		query += " AND date <= ?"
		args = append(args, dateTo)
	}

	var comps []entity.Competition
	database.Connector.Raw(query, args...).Scan(&comps)

	compNames := map[string]bool{}
	for _, c := range comps {
		compNames[c.Name+"_"+c.Date] = true
		switch c.Result {
		case "gold":
			stats.Gold++
		case "silver":
			stats.Silver++
		case "bronze":
			stats.Bronze++
		}
	}
	stats.TotalCompetitions = len(compNames)
	stats.TotalParticipants = len(comps)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
}

func GetMyClubCompetitionsFull(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	var usr entity.User
	database.Connector.First(&usr, userID)

	var comps []CompetitionWithUser
	if usr.ClubID != nil {
		database.Connector.Raw(`
			SELECT c.*, COALESCE(u.name, '') as user_name, COALESCE(u.gender, '') as user_gender FROM competitions c
			LEFT JOIN users u ON c.user_id = u.id
			WHERE c.club_id = ? AND (c.deleted = 0 OR c.deleted IS NULL)
			ORDER BY c.date DESC, c.name
		`, *usr.ClubID).Scan(&comps)
	}
	if comps == nil {
		comps = []CompetitionWithUser{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(comps)
}

func GetMyClubCompetitions(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	var usr entity.User
	database.Connector.First(&usr, userID)

	type CompSummary struct {
		Name string `json:"name"`
		Date string `json:"date"`
		Link string `json:"link"`
	}

	var comps []CompSummary
	if usr.ClubID != nil {
		database.Connector.Raw(`
			SELECT DISTINCT name, date, link FROM competitions
			WHERE club_id = ?
			ORDER BY date DESC
		`, *usr.ClubID).Scan(&comps)
	}
	if comps == nil {
		comps = []CompSummary{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(comps)
}

func GetClubMemberProfile(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	memberID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	var caller entity.User
	database.Connector.First(&caller, userID)

	var member entity.User
	if err := database.Connector.
		Preload("Belts").Preload("Competitions").Preload("Club").
		First(&member, memberID).Error; err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}

	// Must be in the same club
	if caller.ClubID == nil || member.ClubID == nil || *caller.ClubID != *member.ClubID {
		http.Error(w, `{"error":"Not in the same club"}`, http.StatusForbidden)
		return
	}

	// Return public profile only (no email, no password hash, no quiz results)
	type PublicProfile struct {
		ID           uint                 `json:"id"`
		Name         string               `json:"name"`
		PhotoURL     string               `json:"photo_url,omitempty"`
		Bio          string               `json:"bio,omitempty"`
		BirthDate    string               `json:"birth_date,omitempty"`
		Gender       string               `json:"gender,omitempty"`
		Role         string               `json:"role"`
		Club         *entity.Club         `json:"club,omitempty"`
		Belts        []entity.Belt        `json:"belts"`
		Competitions []entity.Competition `json:"competitions"`
	}

	profile := PublicProfile{
		ID:           member.ID,
		Name:         member.Name,
		PhotoURL:     member.PhotoURL,
		Bio:          member.Bio,
		BirthDate:    member.BirthDate,
		Gender:       member.Gender,
		Role:         member.Role,
		Club:         member.Club,
		Belts:        member.Belts,
		Competitions: member.Competitions,
	}
	if profile.Belts == nil {
		profile.Belts = []entity.Belt{}
	}
	if profile.Competitions == nil {
		profile.Competitions = []entity.Competition{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(profile)
}

func UserLeaveClub(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	database.Connector.Model(&entity.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"club_id":     nil,
		"club_status": "",
	})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "left"})
}

func AddLicense(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	var lic entity.License
	if err := json.NewDecoder(r.Body).Decode(&lic); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	if lic.Name == "" || lic.IssuedAt == "" {
		http.Error(w, `{"error":"Name and issued_at are required"}`, http.StatusBadRequest)
		return
	}
	lic.UserID = userID
	database.Connector.Create(&lic)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(lic)
}

func DeleteLicense(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	licID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	database.Connector.Where("id = ? AND user_id = ?", licID, userID).Delete(&entity.License{})
	w.WriteHeader(http.StatusNoContent)
}

func CoachAddLicense(w http.ResponseWriter, r *http.Request) {
	targetID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if !requireManageUser(w, r, uint(targetID)) {
		return
	}
	var lic entity.License
	if err := json.NewDecoder(r.Body).Decode(&lic); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	if lic.Name == "" || lic.IssuedAt == "" {
		http.Error(w, `{"error":"Name and issued_at are required"}`, http.StatusBadRequest)
		return
	}
	lic.UserID = uint(targetID)
	database.Connector.Create(&lic)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(lic)
}

func CoachDeleteLicense(w http.ResponseWriter, r *http.Request) {
	targetID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	licID, _ := strconv.ParseUint(mux.Vars(r)["licId"], 10, 64)
	if !requireManageUser(w, r, uint(targetID)) {
		return
	}
	database.Connector.Where("id = ? AND user_id = ?", licID, targetID).Delete(&entity.License{})
	w.WriteHeader(http.StatusNoContent)
}

func UpdateProfile(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var req struct {
		Name      string `json:"name"`
		PhotoURL  string `json:"photo_url"`
		BirthDate string `json:"birth_date"`
		Gender    string `json:"gender"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	updates := map[string]interface{}{}
	if req.Name != "" {
		updates["name"] = req.Name
	}
	if req.PhotoURL != "" {
		updates["photo_url"] = req.PhotoURL
	}
	if req.Gender != "" {
		updates["gender"] = req.Gender
	}
	if req.BirthDate != "" {
		updates["birth_date"] = req.BirthDate
	}

	if len(updates) == 0 {
		http.Error(w, `{"error":"No fields to update"}`, http.StatusBadRequest)
		return
	}

	if err := database.Connector.Model(&entity.User{}).Where("id = ?", userID).Updates(updates).Error; err != nil {
		http.Error(w, `{"error":"Failed to update profile"}`, http.StatusInternalServerError)
		return
	}

	var user entity.User
	database.Connector.Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("QuizResults").First(&user, userID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user)
}

func UploadPhoto(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	r.ParseMultipartForm(5 << 20) // 5MB max

	file, header, err := r.FormFile("photo")
	if err != nil {
		http.Error(w, `{"error":"No photo file provided"}`, http.StatusBadRequest)
		return
	}
	defer file.Close()

	// Validate file type
	ext := strings.ToLower(filepath.Ext(header.Filename))
	allowed := map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true}
	if !allowed[ext] {
		http.Error(w, `{"error":"Only jpg, png, gif, webp files are allowed"}`, http.StatusBadRequest)
		return
	}

	// Create uploads directory
	uploadDir := "/app/uploads"
	os.MkdirAll(uploadDir, 0755)

	// Generate unique filename
	filename := fmt.Sprintf("user_%d_%d%s", userID, time.Now().UnixNano(), ext)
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

	// Update user photo URL
	photoURL := "/uploads/" + filename
	database.Connector.Model(&entity.User{}).Where("id = ?", userID).Update("photo_url", photoURL)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"photo_url": photoURL})
}

// The highest dan the app records. SJF's own rules cover 1-6 dan; 7-10 dan are
// awarded by EJU/IJF.
const maxDan = 10

// cleanNewBeltDan makes a new belt's dan number consistent: it only means
// something on a black belt, so any other colour carries 0. It reports false
// when the number is out of range.
func cleanNewBeltDan(belt *entity.Belt) bool {
	if belt.Color != "black" {
		belt.Dan = 0
		return true
	}
	return belt.Dan >= 0 && belt.Dan <= maxDan
}

// applyBeltDan puts the dan number into the column updates of an existing belt.
// Changing a belt away from black resets it to 0, and an absent number leaves
// a black belt's dan as it was. It reports false when the number is out of range.
func applyBeltDan(updates map[string]interface{}, existing entity.Belt, newColor string, requested *int) bool {
	color := existing.Color
	if newColor != "" {
		color = newColor
	}
	if color != "black" {
		updates["dan"] = 0
		return true
	}
	if requested != nil {
		if *requested < 0 || *requested > maxDan {
			return false
		}
		updates["dan"] = *requested
	}
	return true
}

func AddBelt(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var belt entity.Belt
	if err := json.NewDecoder(r.Body).Decode(&belt); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if belt.Color == "" || belt.GraduationDate == "" {
		http.Error(w, `{"error":"Color and graduation_date are required"}`, http.StatusBadRequest)
		return
	}

	if !cleanNewBeltDan(&belt) {
		http.Error(w, `{"error":"Invalid dan"}`, http.StatusBadRequest)
		return
	}

	belt.UserID = userID
	// Resolve examiner name if examiner_id provided
	if belt.ExaminerID != nil && belt.ExaminerName == "" {
		var examiner entity.User
		if database.Connector.First(&examiner, *belt.ExaminerID).Error == nil {
			belt.ExaminerName = examiner.Name
		}
	}
	if err := database.Connector.Create(&belt).Error; err != nil {
		http.Error(w, `{"error":"Failed to add belt"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(belt)
}

func UpdateBelt(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	beltID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid belt ID"}`, http.StatusBadRequest)
		return
	}

	var existing entity.Belt
	if err := database.Connector.Where("id = ? AND user_id = ?", beltID, userID).First(&existing).Error; err != nil {
		http.Error(w, `{"error":"Belt not found"}`, http.StatusNotFound)
		return
	}

	var req struct {
		Color          string `json:"color"`
		Dan            *int   `json:"dan"`
		GraduationDate string `json:"graduation_date"`
		ExaminerID     *uint  `json:"examiner_id"`
		ExaminerName   string `json:"examiner_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	updates := map[string]interface{}{}
	if !applyBeltDan(updates, existing, req.Color, req.Dan) {
		http.Error(w, `{"error":"Invalid dan"}`, http.StatusBadRequest)
		return
	}
	if req.Color != "" {
		updates["color"] = req.Color
	}
	if req.GraduationDate != "" {
		updates["graduation_date"] = req.GraduationDate
	}
	if req.ExaminerName != "" {
		updates["examiner_name"] = req.ExaminerName
		updates["examiner_id"] = nil
	} else if req.ExaminerID != nil {
		updates["examiner_id"] = *req.ExaminerID
		var examiner entity.User
		if database.Connector.First(&examiner, *req.ExaminerID).Error == nil {
			updates["examiner_name"] = examiner.Name
		}
	}

	database.Connector.Model(&entity.Belt{}).Where("id = ?", beltID).Updates(updates)

	var belt entity.Belt
	database.Connector.First(&belt, beltID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(belt)
}

func DeleteBelt(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	beltID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid belt ID"}`, http.StatusBadRequest)
		return
	}

	result := database.Connector.Where("id = ? AND user_id = ?", beltID, userID).Delete(&entity.Belt{})
	if result.Error != nil {
		http.Error(w, `{"error":"Failed to delete belt"}`, http.StatusInternalServerError)
		return
	}
	if result.RowsAffected == 0 {
		http.Error(w, `{"error":"Belt not found"}`, http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func AddCompetition(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var comp entity.Competition
	if err := json.NewDecoder(r.Body).Decode(&comp); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if comp.Name == "" || comp.Date == "" {
		http.Error(w, `{"error":"Name and date are required"}`, http.StatusBadRequest)
		return
	}
	if comp.Result == "" {
		comp.Result = "participated"
	}

	comp.UserID = userID
	// Set club_id from user's club
	var usr entity.User
	database.Connector.First(&usr, userID)
	comp.ClubID = usr.ClubID
	if err := database.Connector.Create(&comp).Error; err != nil {
		http.Error(w, `{"error":"Failed to add competition"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(comp)
}

func DeleteCompetition(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	compID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid competition ID"}`, http.StatusBadRequest)
		return
	}

	result := database.Connector.Where("id = ? AND user_id = ?", compID, userID).Delete(&entity.Competition{})
	if result.Error != nil {
		http.Error(w, `{"error":"Failed to delete competition"}`, http.StatusInternalServerError)
		return
	}
	if result.RowsAffected == 0 {
		http.Error(w, `{"error":"Competition not found"}`, http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func SaveQuizResult(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var result entity.QuizResult
	if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if result.Belt == "" || result.TotalQuestions == 0 {
		http.Error(w, `{"error":"Belt and total_questions are required"}`, http.StatusBadRequest)
		return
	}

	result.UserID = userID
	if err := database.Connector.Create(&result).Error; err != nil {
		http.Error(w, `{"error":"Failed to save quiz result"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(result)
}

func GetUserQuizResults(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var results []entity.QuizResult
	if err := database.Connector.Where("user_id = ?", userID).Order("created_at desc").Find(&results).Error; err != nil {
		http.Error(w, `{"error":"Failed to retrieve quiz results"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(results)
}

// Coach endpoints

type CompetitionWithUser struct {
	entity.Competition
	UserName   string `json:"user_name"`
	UserGender string `json:"user_gender"`
}

func GetClubCompetitions(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var comps []CompetitionWithUser

	if role == "admin" {
		// Every club's events, or one club's when the admin narrowed the list
		// with ?club_id=. An older row with no club of its own counts for the
		// club of the person it belongs to.
		where := ""
		args := []interface{}{}
		if id, ok := adminClubFilter(r); ok {
			where = "WHERE COALESCE(c.club_id, u.club_id) = ?"
			args = append(args, id)
		}
		database.Connector.Raw(`
			SELECT c.*, COALESCE(u.name, '') as user_name, COALESCE(u.gender, '') as user_gender FROM competitions c
			LEFT JOIN users u ON c.user_id = u.id
			`+where+`
			ORDER BY c.date DESC, c.name
		`, args...).Scan(&comps)
	} else {
		clubID := getCoachClubID(userID)
		if clubID != nil {
			database.Connector.Raw(`
				SELECT c.*, COALESCE(u.name, '') as user_name, COALESCE(u.gender, '') as user_gender FROM competitions c
				LEFT JOIN users u ON c.user_id = u.id
				WHERE c.club_id = ? AND (c.deleted = 0 OR c.deleted IS NULL)
				ORDER BY c.date DESC, c.name
			`, *clubID).Scan(&comps)
		}
	}

	if comps == nil {
		comps = []CompetitionWithUser{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(comps)
}

type ClubStats struct {
	TotalCompetitions int `json:"total_competitions"`
	TotalParticipants int `json:"total_participants"`
	Gold              int `json:"gold"`
	Silver            int `json:"silver"`
	Bronze            int `json:"bronze"`
}

func GetClubStats(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	dateFrom := r.URL.Query().Get("from")
	dateTo := r.URL.Query().Get("to")

	var stats ClubStats

	var query string
	var args []interface{}

	if role == "admin" {
		query = "SELECT * FROM competitions WHERE 1=1"
		if id, ok := adminClubFilter(r); ok {
			query += " AND club_id = ?"
			args = append(args, id)
		}
	} else {
		clubID := getCoachClubID(userID)
		if clubID == nil {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(stats)
			return
		}
		query = "SELECT * FROM competitions WHERE club_id = ?"
		args = append(args, *clubID)
	}

	if dateFrom != "" {
		query += " AND date >= ?"
		args = append(args, dateFrom)
	}
	if dateTo != "" {
		query += " AND date <= ?"
		args = append(args, dateTo)
	}

	var comps []entity.Competition
	database.Connector.Raw(query, args...).Scan(&comps)

	// Count unique competitions by name+date
	compNames := map[string]bool{}
	for _, c := range comps {
		compNames[c.Name+"_"+c.Date] = true
		switch c.Result {
		case "gold":
			stats.Gold++
		case "silver":
			stats.Silver++
		case "bronze":
			stats.Bronze++
		}
	}
	stats.TotalCompetitions = len(compNames)
	stats.TotalParticipants = len(comps)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
}

func CreateCoachCompetition(w http.ResponseWriter, r *http.Request) {
	coachID := middleware.GetUserIDFromContext(r)

	var req struct {
		Name       string `json:"name"`
		Date       string `json:"date"`
		Link       string `json:"link"`
		StudentIDs []uint `json:"student_ids"`
		Category   string `json:"category"`
		ClubOnly   bool   `json:"club_only"`
		ClubID     *uint  `json:"club_id"` // admins only: the club the event belongs to
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if req.Name == "" || req.Date == "" {
		http.Error(w, `{"error":"Name and date are required"}`, http.StatusBadRequest)
		return
	}

	isAdmin := middleware.GetUserRoleFromContext(r) == "admin"

	// If no participants, add the coach so the event exists and can be expanded to
	// add people. An admin belongs to no club, so the empty event is the club's
	// (and has no participant until someone is added).
	if len(req.StudentIDs) == 0 {
		if isAdmin {
			if req.ClubID == nil {
				http.Error(w, `{"error":"Choose a club for the event"}`, http.StatusBadRequest)
				return
			}
			req.StudentIDs = []uint{0}
		} else {
			req.StudentIDs = []uint{coachID}
		}
	}

	for _, sid := range req.StudentIDs {
		if sid != 0 && !requireManageUser(w, r, sid) {
			return
		}
	}

	// A coach's events belong to their club. An admin's belong to the club they
	// named, or else to each participant's own club.
	ownClub := getCoachClubID(coachID)
	clubFor := func(sid uint) *uint {
		if !isAdmin {
			return ownClub
		}
		if req.ClubID != nil {
			return req.ClubID
		}
		var person entity.User
		if sid != 0 && database.Connector.First(&person, sid).Error == nil {
			return person.ClubID
		}
		return nil
	}

	var created []entity.Competition
	for _, sid := range req.StudentIDs {
		comp := entity.Competition{
			UserID:   sid,
			ClubID:   clubFor(sid),
			Name:     req.Name,
			Date:     req.Date,
			Link:     req.Link,
			Result:   "participated",
			Category: req.Category,
		}
		if err := database.Connector.Create(&comp).Error; err != nil {
			continue
		}
		created = append(created, comp)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(created)
}

func UpdateCompetitionCategory(w http.ResponseWriter, r *http.Request) {
	compID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid competition ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageCompetition(w, r, uint(compID)) {
		return
	}

	var req struct {
		Category string `json:"category"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	database.Connector.Model(&entity.Competition{}).Where("id = ?", compID).Update("category", req.Category)

	var comp entity.Competition
	database.Connector.First(&comp, compID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(comp)
}

func UpdateCompetitionEvent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldName string `json:"old_name"`
		OldDate string `json:"old_date"`
		Name    string `json:"name"`
		Date    string `json:"date"`
		Link    string `json:"link"`
		ClubID  *uint  `json:"club_id"` // admins only: which club's event
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	clubID := eventClub(r, req.ClubID)
	if !requireClubForEvents(w, r, clubID) {
		return
	}

	updates := map[string]interface{}{}
	if req.Name != "" {
		updates["name"] = req.Name
	}
	if req.Date != "" {
		updates["date"] = req.Date
	}
	updates["link"] = req.Link

	query := database.Connector.Model(&entity.Competition{}).Where("name = ? AND date = ?", req.OldName, req.OldDate)
	if clubID != nil {
		query = query.Where("club_id = ?", *clubID)
	}
	query.Updates(updates)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
}

func DeleteCompetitionEntry(w http.ResponseWriter, r *http.Request) {
	compID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid competition ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageCompetition(w, r, uint(compID)) {
		return
	}

	// Check if this is the last participant — if so, keep as empty placeholder
	var comp entity.Competition
	database.Connector.First(&comp, compID)

	var count int
	database.Connector.Model(&entity.Competition{}).Where("name = ? AND date = ? AND club_id = ?", comp.Name, comp.Date, comp.ClubID).Count(&count)

	if count <= 1 {
		// Last participant — zero out instead of deleting
		database.Connector.Model(&comp).Updates(map[string]interface{}{"user_id": 0, "result": "", "category": ""})
	} else {
		database.Connector.Where("id = ?", compID).Delete(&entity.Competition{})
	}

	w.WriteHeader(http.StatusNoContent)
}

func DeleteCompetitionEvent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Date   string `json:"date"`
		ClubID *uint  `json:"club_id"` // admins only: which club's event
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	clubID := eventClub(r, req.ClubID)
	if !requireClubForEvents(w, r, clubID) {
		return
	}

	query := database.Connector.Model(&entity.Competition{}).Where("name = ? AND date = ?", req.Name, req.Date)
	if clubID != nil {
		query = query.Where("club_id = ?", *clubID)
	}
	query.Update("deleted", true)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "deleted"})
}

func RestoreCompetitionEvent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		Date   string `json:"date"`
		ClubID *uint  `json:"club_id"` // admins only: which club's event
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	clubID := eventClub(r, req.ClubID)
	if !requireClubForEvents(w, r, clubID) {
		return
	}

	query := database.Connector.Model(&entity.Competition{}).Where("name = ? AND date = ?", req.Name, req.Date)
	if clubID != nil {
		query = query.Where("club_id = ?", *clubID)
	}
	query.Update("deleted", false)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "restored"})
}

func UpdateCompetitionWeightClass(w http.ResponseWriter, r *http.Request) {
	compID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if !requireManageCompetition(w, r, uint(compID)) {
		return
	}
	var req struct {
		WeightClass string `json:"weight_class"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	defer r.Body.Close()
	database.Connector.Model(&entity.Competition{}).Where("id = ?", compID).Update("weight_class", req.WeightClass)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
}

func UpdateCompetitionResult(w http.ResponseWriter, r *http.Request) {
	compID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid competition ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageCompetition(w, r, uint(compID)) {
		return
	}

	var req struct {
		Result string `json:"result"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	validResults := map[string]bool{"gold": true, "silver": true, "bronze": true, "participated": true}
	if !validResults[req.Result] {
		http.Error(w, `{"error":"Result must be gold, silver, bronze, or participated"}`, http.StatusBadRequest)
		return
	}

	if err := database.Connector.Model(&entity.Competition{}).Where("id = ?", compID).Update("result", req.Result).Error; err != nil {
		http.Error(w, `{"error":"Failed to update result"}`, http.StatusInternalServerError)
		return
	}

	var comp entity.Competition
	database.Connector.First(&comp, compID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(comp)
}

func setHasPassword(users ...*entity.User) {
	for _, u := range users {
		u.HasPassword = u.PasswordHash != ""
	}
}

func setHasPasswordSlice(users []entity.User) {
	for i := range users {
		users[i].HasPassword = users[i].PasswordHash != ""
	}
}

func getCoachClubID(coachID uint) *uint {
	var coach entity.User
	database.Connector.First(&coach, coachID)
	if coach.ClubStatus != "approved" {
		return nil
	}
	return coach.ClubID
}

func GetAvailableStudents(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	clubID := getCoachClubID(userID)

	if clubID == nil && middleware.GetUserRoleFromContext(r) != "admin" {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]entity.User{})
		return
	}

	var students []entity.User
	query := database.Connector.Where("role = ?", "student")
	if clubID != nil {
		query = query.Where("club_id = ?", *clubID)
	}

	// Exclude already assigned
	var assigned []entity.CoachStudent
	database.Connector.Where("coach_id = ?", userID).Find(&assigned)
	assignedIDs := make([]uint, len(assigned))
	for i, cs := range assigned {
		assignedIDs[i] = cs.StudentID
	}
	if len(assignedIDs) > 0 {
		query = query.Where("id NOT IN (?)", assignedIDs)
	}

	query.Find(&students)
	if students == nil {
		students = []entity.User{}
	}
	setHasPasswordSlice(students)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(students)
}

func CoachCreateStudent(w http.ResponseWriter, r *http.Request) {
	coachID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var req struct {
		Name        string `json:"name"`
		ClubID      *uint  `json:"club_id"`
		NewClubName string `json:"new_club_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if req.Name == "" {
		http.Error(w, `{"error":"Name is required"}`, http.StatusBadRequest)
		return
	}

	// Determine club: explicit > new club > coach's club
	var clubID *uint
	if req.NewClubName != "" {
		// Same rule as every other new club: private until an admin approves it,
		// unless an admin is the one creating it.
		clubName, ok := vetNewClubName(w, coachID, role, req.NewClubName)
		if !ok {
			return
		}
		status := entity.ClubStatusPending
		if role == "admin" {
			status = entity.ClubStatusApproved
		}
		club := newClubRecord(clubName, status)
		if status == entity.ClubStatusPending {
			now := time.Now()
			club.ApplicantID = &coachID
			club.AppliedAt = &now
		}
		if err := database.Connector.Create(&club).Error; err != nil {
			http.Error(w, `{"error":"Failed to create club"}`, http.StatusInternalServerError)
			return
		}
		clubID = &club.ID
		if status == entity.ClubStatusPending {
			var coach entity.User
			database.Connector.First(&coach, coachID)
			go notifyAdminsOfClub(club, coach)
		}
	} else if req.ClubID != nil {
		if own := getCoachClubID(coachID); role != "admin" && (own == nil || *own != *req.ClubID) {
			http.Error(w, `{"error":"You can only add students to your own club"}`, http.StatusForbidden)
			return
		}
		clubID = req.ClubID
	} else {
		clubID = getCoachClubID(coachID)
	}

	// An admin belongs to no club, so there is nothing to default to: the student
	// has to be put into a club that exists.
	if role == "admin" {
		if clubID == nil {
			http.Error(w, `{"error":"Choose a club for the student"}`, http.StatusBadRequest)
			return
		}
		var n int
		database.Connector.Model(&entity.Club{}).Where("id = ?", *clubID).Count(&n)
		if n == 0 {
			http.Error(w, `{"error":"Club not found"}`, http.StatusNotFound)
			return
		}
	}

	student := entity.User{
		Name:   req.Name,
		Role:   "student",
		ClubID: clubID,
	}
	if err := database.Connector.Create(&student).Error; err != nil {
		http.Error(w, `{"error":"Failed to create student"}`, http.StatusInternalServerError)
		return
	}

	// Auto-assign to this coach
	cs := entity.CoachStudent{CoachID: coachID, StudentID: student.ID}
	database.Connector.Create(&cs)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(student)
}

func CoachAddStudent(w http.ResponseWriter, r *http.Request) {
	coachID := middleware.GetUserIDFromContext(r)

	var req struct {
		StudentID uint `json:"student_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if middleware.GetUserRoleFromContext(r) != "admin" {
		var target entity.User
		if database.Connector.First(&target, req.StudentID).Error != nil ||
			target.Role != "student" || !sameClub(getCoachClubID(coachID), &target) {
			http.Error(w, `{"error":"You can only add students from your own club"}`, http.StatusForbidden)
			return
		}
	}

	cs := entity.CoachStudent{CoachID: coachID, StudentID: req.StudentID}
	if err := database.Connector.Create(&cs).Error; err != nil {
		http.Error(w, `{"error":"Failed to add student"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(cs)
}

func CoachRemoveStudent(w http.ResponseWriter, r *http.Request) {
	coachID := middleware.GetUserIDFromContext(r)
	studentID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid student ID"}`, http.StatusBadRequest)
		return
	}

	if middleware.GetUserRoleFromContext(r) != "admin" {
		var target entity.User
		if database.Connector.First(&target, studentID).Error != nil ||
			target.Role == "admin" || !sameClub(getCoachClubID(coachID), &target) {
			http.Error(w, `{"error":"You can only remove students from your own club"}`, http.StatusForbidden)
			return
		}
	}

	// Remove coach-student association
	database.Connector.Where("coach_id = ? AND student_id = ?", coachID, studentID).Delete(&entity.CoachStudent{})

	// Remove student from club
	database.Connector.Model(&entity.User{}).Where("id = ?", studentID).Updates(map[string]interface{}{
		"club_id":     nil,
		"club_status": "",
	})

	w.WriteHeader(http.StatusNoContent)
}

func GetStudents(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var students []entity.User

	if role == "admin" {
		// Every student, or one club's with ?club_id=.
		q := database.Connector.Where("role = ?", "student")
		if id, ok := adminClubFilter(r); ok {
			q = q.Where("club_id = ?", id)
		}
		q.Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("QuizResults").Preload("Club").
			Find(&students)
	} else {
		// Coach: get students in same club
		clubID := getCoachClubID(userID)
		if clubID != nil {
			database.Connector.Where("role = ? AND club_id = ?", "student", *clubID).
				Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("QuizResults").Preload("Club").
				Find(&students)
		}
	}

	if students == nil {
		students = []entity.User{}
	}
	setHasPasswordSlice(students)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(students)
}

func GetStudentProfile(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	studentID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid student ID"}`, http.StatusBadRequest)
		return
	}

	// Coach can view students in their club or assigned to them
	if role == "coach" {
		clubID := getCoachClubID(userID)
		var student entity.User
		database.Connector.First(&student, studentID)

		inClub := clubID != nil && student.ClubID != nil && *clubID == *student.ClubID
		var cs entity.CoachStudent
		assigned := database.Connector.Where("coach_id = ? AND student_id = ?", userID, studentID).First(&cs).Error == nil

		if !inClub && !assigned {
			http.Error(w, `{"error":"Not authorized to view this student"}`, http.StatusForbidden)
			return
		}
	}

	var student entity.User
	if err := database.Connector.
		Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("QuizResults").
		First(&student, studentID).Error; err != nil {
		http.Error(w, `{"error":"Student not found"}`, http.StatusNotFound)
		return
	}
	setHasPassword(&student)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(student)
}

func CoachAddBelt(w http.ResponseWriter, r *http.Request) {
	coachID := middleware.GetUserIDFromContext(r)
	studentID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid student ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	var belt entity.Belt
	if err := json.NewDecoder(r.Body).Decode(&belt); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if belt.Color == "" || belt.GraduationDate == "" {
		http.Error(w, `{"error":"Color and graduation_date are required"}`, http.StatusBadRequest)
		return
	}

	if !cleanNewBeltDan(&belt) {
		http.Error(w, `{"error":"Invalid dan"}`, http.StatusBadRequest)
		return
	}

	belt.UserID = uint(studentID)

	// Default examiner to current coach if not specified and no custom name
	if belt.ExaminerID == nil && belt.ExaminerName == "" {
		belt.ExaminerID = &coachID
	}
	// Resolve examiner name from ID
	if belt.ExaminerID != nil && belt.ExaminerName == "" {
		var examiner entity.User
		if database.Connector.First(&examiner, *belt.ExaminerID).Error == nil {
			belt.ExaminerName = examiner.Name
		}
	}

	if err := database.Connector.Create(&belt).Error; err != nil {
		http.Error(w, `{"error":"Failed to add belt"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(belt)
}

func CoachUpdateBelt(w http.ResponseWriter, r *http.Request) {
	studentID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	beltID, _ := strconv.ParseUint(mux.Vars(r)["beltId"], 10, 64)
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	var existing entity.Belt
	if err := database.Connector.Where("id = ? AND user_id = ?", beltID, studentID).First(&existing).Error; err != nil {
		http.Error(w, `{"error":"Belt not found"}`, http.StatusNotFound)
		return
	}

	var req struct {
		Color          string `json:"color"`
		Dan            *int   `json:"dan"`
		GraduationDate string `json:"graduation_date"`
		ExaminerID     *uint  `json:"examiner_id"`
		ExaminerName   string `json:"examiner_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	updates := map[string]interface{}{}
	if !applyBeltDan(updates, existing, req.Color, req.Dan) {
		http.Error(w, `{"error":"Invalid dan"}`, http.StatusBadRequest)
		return
	}
	if req.Color != "" {
		updates["color"] = req.Color
	}
	if req.GraduationDate != "" {
		updates["graduation_date"] = req.GraduationDate
	}
	if req.ExaminerName != "" {
		updates["examiner_name"] = req.ExaminerName
		updates["examiner_id"] = nil
	} else if req.ExaminerID != nil {
		updates["examiner_id"] = *req.ExaminerID
		var examiner entity.User
		if database.Connector.First(&examiner, *req.ExaminerID).Error == nil {
			updates["examiner_name"] = examiner.Name
		}
	}

	database.Connector.Model(&entity.Belt{}).Where("id = ?", beltID).Updates(updates)

	var belt entity.Belt
	database.Connector.First(&belt, beltID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(belt)
}

func CoachDeleteBelt(w http.ResponseWriter, r *http.Request) {
	studentID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	beltID, _ := strconv.ParseUint(mux.Vars(r)["beltId"], 10, 64)
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	result := database.Connector.Where("id = ? AND user_id = ?", beltID, studentID).Delete(&entity.Belt{})
	if result.RowsAffected == 0 {
		http.Error(w, `{"error":"Belt not found"}`, http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func CoachAddCompetition(w http.ResponseWriter, r *http.Request) {
	studentID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid student ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	var comp entity.Competition
	if err := json.NewDecoder(r.Body).Decode(&comp); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if comp.Name == "" || comp.Date == "" {
		http.Error(w, `{"error":"Name and date are required"}`, http.StatusBadRequest)
		return
	}
	if comp.Result == "" {
		comp.Result = "participated"
	}

	comp.UserID = uint(studentID)
	// Set club_id from the coach's club
	coachID := middleware.GetUserIDFromContext(r)
	clubID := getCoachClubID(coachID)
	comp.ClubID = clubID
	if err := database.Connector.Create(&comp).Error; err != nil {
		http.Error(w, `{"error":"Failed to add competition"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(comp)
}

func CoachDeleteCompetition(w http.ResponseWriter, r *http.Request) {
	studentID, _ := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	compID, _ := strconv.ParseUint(mux.Vars(r)["compId"], 10, 64)
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	result := database.Connector.Where("id = ? AND user_id = ?", compID, studentID).Delete(&entity.Competition{})
	if result.RowsAffected == 0 {
		http.Error(w, `{"error":"Competition not found"}`, http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func CoachUpdateStudentProfile(w http.ResponseWriter, r *http.Request) {
	studentID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid student ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	var req struct {
		Name      string `json:"name"`
		PhotoURL  string `json:"photo_url"`
		Email     string `json:"email"`
		BirthDate string `json:"birth_date"`
		Gender    string `json:"gender"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	updates := map[string]interface{}{}
	if req.Name != "" {
		updates["name"] = req.Name
	}
	if req.PhotoURL != "" {
		updates["photo_url"] = req.PhotoURL
	}
	if req.Email != "" {
		req.Email = strings.TrimSpace(strings.ToLower(req.Email))
		var existing entity.User
		if database.Connector.Where("email = ? AND id != ?", req.Email, studentID).First(&existing).Error == nil {
			http.Error(w, `{"error":"Email already in use"}`, http.StatusConflict)
			return
		}
		updates["email"] = req.Email
	}
	if req.BirthDate != "" {
		updates["birth_date"] = req.BirthDate
	}
	if req.Gender != "" {
		updates["gender"] = req.Gender
	}

	if len(updates) > 0 {
		database.Connector.Model(&entity.User{}).Where("id = ?", studentID).Updates(updates)
	}

	var user entity.User
	database.Connector.Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("QuizResults").First(&user, studentID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user)
}

// maxInvitesUnapprovedClub is how many account invitations a coach may send per
// day while their club is still waiting for approval.
const maxInvitesUnapprovedClub = 10

func InviteStudent(w http.ResponseWriter, r *http.Request) {
	studentID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid student ID"}`, http.StatusBadRequest)
		return
	}
	if !requireManageUser(w, r, uint(studentID)) {
		return
	}

	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))
	if req.Email == "" {
		http.Error(w, `{"error":"Email is required"}`, http.StatusBadRequest)
		return
	}

	// Check email not taken by another user
	var existing entity.User
	if database.Connector.Where("email = ? AND id != ?", req.Email, studentID).First(&existing).Error == nil {
		http.Error(w, `{"error":"Email already in use by another account"}`, http.StatusConflict)
		return
	}

	// This sends mail to any address it is given, and anyone can run a club that
	// nobody at JudoQuiz has looked at yet, so until the club is approved the
	// number of invitations is capped.
	if inviter := middleware.GetUserIDFromContext(r); middleware.GetUserRoleFromContext(r) != "admin" {
		if own := getCoachClubID(inviter); own == nil || !clubIsApproved(*own) {
			if ok, _ := middleware.Allow(fmt.Sprintf("invite:%d", inviter), maxInvitesUnapprovedClub, 24*time.Hour); !ok {
				http.Error(w, fmt.Sprintf(`{"error":"Your club is waiting for approval, so you can send up to %d invitations a day until it is approved."}`, maxInvitesUnapprovedClub), http.StatusTooManyRequests)
				return
			}
		}
	}

	// Set email on student
	database.Connector.Model(&entity.User{}).Where("id = ?", studentID).Update("email", req.Email)

	// Create invite token
	token := email.GenerateToken()
	vt := entity.VerificationToken{
		Email:     req.Email,
		Token:     token,
		Purpose:   "invite",
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour), // 7 days
	}
	database.Connector.Create(&vt)

	// Get coach name for the invite email
	coachID := middleware.GetUserIDFromContext(r)
	var coach entity.User
	database.Connector.First(&coach, coachID)
	clubName := ""
	if coach.ClubID != nil {
		var club entity.Club
		database.Connector.First(&club, *coach.ClubID)
		clubName = club.Name
	}

	link := fmt.Sprintf("%s/accept-invite?token=%s", os.Getenv("FRONTEND_URL"), token)
	email.SendAccountInvite(req.Email, coach.Name, clubName, link)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "Invite sent"})
}

// Admin endpoints

func AdminDashboard(w http.ResponseWriter, r *http.Request) {
	type UserActivity struct {
		ID          uint       `json:"id"`
		Name        string     `json:"name"`
		Email       string     `json:"email"`
		Role        string     `json:"role"`
		ClubName    string     `json:"club_name"`
		LastLoginAt *time.Time `json:"last_login_at"`
		LastSeenAt  *time.Time `json:"last_seen_at"`
		CreatedAt   time.Time  `json:"created_at"`
	}

	var users []UserActivity
	database.Connector.Raw(`
		SELECT u.id, u.name, COALESCE(u.email, '') as email, u.role,
			COALESCE(c.name, '') as club_name, u.last_login_at, u.last_seen_at, u.created_at
		FROM users u
		LEFT JOIN clubs c ON u.club_id = c.id
		ORDER BY COALESCE(u.last_seen_at, u.last_login_at) DESC
	`).Scan(&users)

	var totalStudents, totalCoaches, totalAdmins, activeThisWeek, activeThisMonth, neverActive int
	now := time.Now()
	weekAgo := now.AddDate(0, 0, -7)
	monthAgo := now.AddDate(0, -1, 0)

	for _, u := range users {
		switch u.Role {
		case "student":
			totalStudents++
		case "coach":
			totalCoaches++
		case "admin":
			totalAdmins++
		}

		// Activity means "last used the app", which is last_seen_at. Fall back to
		// last_login_at for rows written before last_seen_at existed.
		lastActive := u.LastSeenAt
		if lastActive == nil || (u.LastLoginAt != nil && u.LastLoginAt.After(*lastActive)) {
			if u.LastLoginAt != nil {
				lastActive = u.LastLoginAt
			}
		}

		if lastActive == nil {
			neverActive++
		} else {
			if lastActive.After(weekAgo) {
				activeThisWeek++
			}
			if lastActive.After(monthAgo) {
				activeThisMonth++
			}
		}
	}

	result := map[string]interface{}{
		"total_users":       len(users),
		"total_students":    totalStudents,
		"total_coaches":     totalCoaches,
		"total_admins":      totalAdmins,
		"active_this_week":  activeThisWeek,
		"active_this_month": activeThisMonth,
		"never_logged_in":   neverActive,
		"users":             users,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func AdminCreateCoach(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string `json:"name"`
		ClubID *uint  `json:"club_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if req.Name == "" {
		http.Error(w, `{"error":"Name is required"}`, http.StatusBadRequest)
		return
	}

	// An admin belongs to no club, so the coach's club has to be named.
	if req.ClubID == nil {
		http.Error(w, `{"error":"Choose a club for the coach"}`, http.StatusBadRequest)
		return
	}
	var n int
	database.Connector.Model(&entity.Club{}).Where("id = ?", *req.ClubID).Count(&n)
	if n == 0 {
		http.Error(w, `{"error":"Club not found"}`, http.StatusNotFound)
		return
	}

	coach := entity.User{
		Name:          req.Name,
		Role:          "coach",
		ClubID:        req.ClubID,
		ClubStatus:    "approved",
		EmailVerified: true,
	}
	if err := database.Connector.Create(&coach).Error; err != nil {
		http.Error(w, `{"error":"Failed to create coach"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(coach)
}

func GetAllUsers(w http.ResponseWriter, r *http.Request) {
	var users []entity.User
	database.Connector.Find(&users)
	// Lets the list tell someone who signed up (and so can be sent a new
	// verification link) from a profile a coach added.
	setHasPasswordSlice(users)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(users)
}

func UpdateUserRole(w http.ResponseWriter, r *http.Request) {
	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	validRoles := map[string]bool{"student": true, "coach": true, "admin": true}
	if !validRoles[req.Role] {
		http.Error(w, `{"error":"Role must be student, coach, or admin"}`, http.StatusBadRequest)
		return
	}

	updates := map[string]interface{}{"role": req.Role}
	if req.Role == "admin" {
		// An admin runs JudoQuiz and belongs to no club.
		updates["club_id"] = nil
		updates["club_status"] = ""
	}
	if err := database.Connector.Model(&entity.User{}).Where("id = ?", targetID).Updates(updates).Error; err != nil {
		http.Error(w, `{"error":"Failed to update role"}`, http.StatusInternalServerError)
		return
	}

	var user entity.User
	database.Connector.First(&user, targetID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user)
}

func UpdateUserEmail(w http.ResponseWriter, r *http.Request) {
	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	req.Email = strings.TrimSpace(strings.ToLower(req.Email))

	// Check email not taken by another user
	if req.Email != "" {
		var existing entity.User
		if database.Connector.Where("email = ? AND id != ?", req.Email, targetID).First(&existing).Error == nil {
			http.Error(w, `{"error":"Email already in use by another account"}`, http.StatusConflict)
			return
		}
	}

	database.Connector.Model(&entity.User{}).Where("id = ?", targetID).Update("email", req.Email)

	var user entity.User
	database.Connector.First(&user, targetID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user)
}

func AssignStudentToCoach(w http.ResponseWriter, r *http.Request) {
	currentUserID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var req struct {
		CoachID   uint `json:"coach_id"`
		StudentID uint `json:"student_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	// Coach can only assign to themselves
	if role == "coach" && req.CoachID != currentUserID {
		http.Error(w, `{"error":"Coaches can only assign students to themselves"}`, http.StatusForbidden)
		return
	}

	cs := entity.CoachStudent{CoachID: req.CoachID, StudentID: req.StudentID}
	if err := database.Connector.Create(&cs).Error; err != nil {
		http.Error(w, `{"error":"Failed to assign student"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(cs)
}

func RemoveStudentFromCoach(w http.ResponseWriter, r *http.Request) {
	currentUserID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	csID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid ID"}`, http.StatusBadRequest)
		return
	}

	// Coach can only remove their own assignments
	query := database.Connector.Where("id = ?", csID)
	if role == "coach" {
		query = query.Where("coach_id = ?", currentUserID)
	}

	result := query.Delete(&entity.CoachStudent{})
	if result.Error != nil {
		http.Error(w, `{"error":"Failed to remove assignment"}`, http.StatusInternalServerError)
		return
	}
	if result.RowsAffected == 0 {
		http.Error(w, `{"error":"Assignment not found"}`, http.StatusNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func GetClubCoaches(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var coaches []entity.User
	if role == "admin" {
		// An admin belongs to no club: every club's coaches, or one club's with
		// ?club_id=.
		q := database.Connector.Where("role = ? AND club_id IS NOT NULL AND club_status = ?", "coach", "approved")
		if id, ok := adminClubFilter(r); ok {
			q = q.Where("club_id = ?", id)
		}
		q.Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("Club").Find(&coaches)
	} else if clubID := getCoachClubID(userID); clubID != nil {
		database.Connector.Where("club_id = ? AND club_status = ? AND role = ?", *clubID, "approved", "coach").
			Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("Club").Find(&coaches)
	}
	if coaches == nil {
		coaches = []entity.User{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(coaches)
}

// GetAllCoaches lists every coach with their club, for the admin's Coaches tab,
// which groups them by club. Admins are not listed: they run JudoQuiz and belong
// to no club, and a club's own admins are its coaches. People whose request to
// join a club is still waiting are left out too; they show up under the join
// requests instead. GetClubCoaches is the per-club version.
func GetAllCoaches(w http.ResponseWriter, r *http.Request) {
	var coaches []entity.User
	database.Connector.
		Where("role = ? AND (club_id IS NULL OR COALESCE(club_status, '') <> ?)", "coach", "pending").
		Preload("Club").Order("name").Find(&coaches)
	if coaches == nil {
		coaches = []entity.User{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(coaches)
}

func GetCoachProfile(w http.ResponseWriter, r *http.Request) {
	coachID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid coach ID"}`, http.StatusBadRequest)
		return
	}

	var coach entity.User
	if err := database.Connector.
		Preload("Belts").Preload("Licenses").Preload("Competitions").Preload("Club").
		First(&coach, coachID).Error; err != nil {
		http.Error(w, `{"error":"Coach not found"}`, http.StatusNotFound)
		return
	}

	if middleware.GetUserRoleFromContext(r) != "admin" &&
		(coach.Role != "coach" || !sameClub(getCoachClubID(middleware.GetUserIDFromContext(r)), &coach)) {
		http.Error(w, `{"error":"Not authorized for this coach"}`, http.StatusForbidden)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(coach)
}

// Club management (coach)

func GetAllClubsPublic(w http.ResponseWriter, r *http.Request) {
	writeApprovedClubs(w)
}

func CoachCreateClub(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	name, ok := vetNewClubName(w, userID, role, req.Name)
	if !ok {
		return
	}

	// The coach can start using the club straight away, but it isn't listed
	// publicly until a JudoQuiz admin approves it. Admins skip that step.
	status := entity.ClubStatusPending
	if role == "admin" {
		status = entity.ClubStatusApproved
	}
	club := newClubRecord(name, status)
	if status == entity.ClubStatusPending {
		now := time.Now()
		club.ApplicantID = &userID
		club.AppliedAt = &now
	}
	if err := database.Connector.Create(&club).Error; err != nil {
		http.Error(w, `{"error":"Failed to create club"}`, http.StatusInternalServerError)
		return
	}

	// Auto-assign and approve the creator. An admin runs JudoQuiz and joins no club.
	if role != "admin" {
		database.Connector.Model(&entity.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
			"club_id":     club.ID,
			"club_status": "approved",
		})
	}

	if status == entity.ClubStatusPending {
		var creator entity.User
		database.Connector.First(&creator, userID)
		go notifyAdminsOfClub(club, creator)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(club)
}

func CoachJoinClub(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	if middleware.GetUserRoleFromContext(r) == "admin" {
		http.Error(w, `{"error":"Admins run JudoQuiz and don't belong to a club"}`, http.StatusForbidden)
		return
	}

	var req struct {
		ClubID uint `json:"club_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if !clubIsApproved(req.ClubID) {
		http.Error(w, `{"error":"Club not found"}`, http.StatusNotFound)
		return
	}

	database.Connector.Model(&entity.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"club_id":     req.ClubID,
		"club_status": "pending",
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "pending"})
}

func GetClubRequests(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	var pending []entity.User

	if role == "admin" {
		database.Connector.Where("club_status = ?", "pending").Preload("Club").Find(&pending)
	} else {
		clubID := getCoachClubID(userID)
		if clubID != nil {
			database.Connector.Where("club_id = ? AND club_status = ?", *clubID, "pending").Preload("Club").Find(&pending)
		}
	}

	if pending == nil {
		pending = []entity.User{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(pending)
}

func ApproveCoach(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	// Verify permission: admin or approved coach in same club
	var target entity.User
	database.Connector.First(&target, targetID)

	if role != "admin" {
		clubID := getCoachClubID(userID)
		var approver entity.User
		database.Connector.First(&approver, userID)
		if clubID == nil || target.ClubID == nil || *clubID != *target.ClubID || approver.ClubStatus != "approved" {
			http.Error(w, `{"error":"Not authorized to approve"}`, http.StatusForbidden)
			return
		}
	}

	database.Connector.Model(&entity.User{}).Where("id = ?", targetID).Update("club_status", "approved")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "approved"})
}

func RejectCoach(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)
	role := middleware.GetUserRoleFromContext(r)

	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	var target entity.User
	database.Connector.First(&target, targetID)

	if role != "admin" {
		clubID := getCoachClubID(userID)
		var approver entity.User
		database.Connector.First(&approver, userID)
		if clubID == nil || target.ClubID == nil || *clubID != *target.ClubID || approver.ClubStatus != "approved" {
			http.Error(w, `{"error":"Not authorized"}`, http.StatusForbidden)
			return
		}
	}

	// Remove club association
	database.Connector.Model(&entity.User{}).Where("id = ?", targetID).Updates(map[string]interface{}{
		"club_id":     nil,
		"club_status": "",
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "rejected"})
}

// Club management (admin)

func GetAllClubs(w http.ResponseWriter, r *http.Request) {
	var clubs []entity.Club
	database.Connector.Find(&clubs)
	if clubs == nil {
		clubs = []entity.Club{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(clubs)
}

func CreateClub(w http.ResponseWriter, r *http.Request) {
	var club entity.Club
	if err := json.NewDecoder(r.Body).Decode(&club); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if club.Name == "" {
		http.Error(w, `{"error":"Club name is required"}`, http.StatusBadRequest)
		return
	}

	// Only the name comes from the request. The admin is the one who approves
	// clubs, so this one is public from the start.
	club = newClubRecord(club.Name, entity.ClubStatusApproved)
	if err := database.Connector.Create(&club).Error; err != nil {
		http.Error(w, `{"error":"Failed to create club"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(club)
}

func DeleteClub(w http.ResponseWriter, r *http.Request) {
	clubID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid club ID"}`, http.StatusBadRequest)
		return
	}

	database.Connector.Where("id = ?", clubID).Delete(&entity.Club{})
	w.WriteHeader(http.StatusNoContent)
}

// AdminResendVerification (admin) mails an account a fresh email-verification
// link. It is for people who signed up and never got, or couldn't find, the
// first one (it often lands in spam). A profile a coach added has no password
// and was never signed up, so a verification link means nothing to it: the club
// invite is the way to bring that person in.
func AdminResendVerification(w http.ResponseWriter, r *http.Request) {
	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	var user entity.User
	if err := database.Connector.First(&user, targetID).Error; err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}
	switch {
	case user.Email == "":
		http.Error(w, `{"error":"This user has no email address."}`, http.StatusBadRequest)
		return
	case user.EmailVerified:
		http.Error(w, `{"error":"This user has already verified their email."}`, http.StatusConflict)
		return
	case user.PasswordHash == "":
		http.Error(w, `{"error":"This profile was added by a coach and has never signed up, so there is nothing to verify. Send a club invite instead."}`, http.StatusBadRequest)
		return
	}

	// A few tries cover a mail that went astray; more than that is a mail flood.
	if ok, wait := middleware.Allow(fmt.Sprintf("adminresend:%d", user.ID), 3, 10*time.Minute); !ok {
		http.Error(w, fmt.Sprintf(`{"error":"A link was just sent to this address. Try again in %d minutes."}`, int(wait.Minutes())+1), http.StatusTooManyRequests)
		return
	}

	if err := sendRegisterLink(user.Email); err != nil {
		http.Error(w, `{"error":"The email could not be sent. Check the mail settings and try again."}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "sent", "email": user.Email})
}

func DeleteUser(w http.ResponseWriter, r *http.Request) {
	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	// Don't allow deleting yourself
	adminID := middleware.GetUserIDFromContext(r)
	if uint(targetID) == adminID {
		http.Error(w, `{"error":"Cannot delete your own account"}`, http.StatusBadRequest)
		return
	}

	// Delete related data
	database.Connector.Where("user_id = ?", targetID).Delete(&entity.Belt{})
	database.Connector.Where("user_id = ?", targetID).Delete(&entity.Competition{})
	database.Connector.Where("user_id = ?", targetID).Delete(&entity.QuizResult{})
	database.Connector.Where("user_id = ?", targetID).Delete(&entity.License{})
	database.Connector.Where("coach_id = ? OR student_id = ?", targetID, targetID).Delete(&entity.CoachStudent{})
	database.Connector.Where("id = ?", targetID).Delete(&entity.User{})

	w.WriteHeader(http.StatusNoContent)
}

func MergePreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID uint `json:"target_id"`
		SourceID uint `json:"source_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if req.TargetID == 0 || req.SourceID == 0 {
		http.Error(w, `{"error":"Both target_id and source_id are required"}`, http.StatusBadRequest)
		return
	}

	var target, source entity.User
	if err := database.Connector.Preload("Belts").Preload("Competitions").Preload("Licenses").Preload("Club").
		First(&target, req.TargetID).Error; err != nil {
		http.Error(w, `{"error":"Target user not found"}`, http.StatusNotFound)
		return
	}
	if err := database.Connector.Preload("Belts").Preload("Competitions").Preload("Licenses").Preload("Club").
		First(&source, req.SourceID).Error; err != nil {
		http.Error(w, `{"error":"Source user not found"}`, http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"target": target,
		"source": source,
	})
}

func MergeUsers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetID         uint   `json:"target_id"`
		SourceID         uint   `json:"source_id"`
		KeepBeltIDs      []uint `json:"keep_belt_ids"`
		KeepCompIDs      []uint `json:"keep_competition_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if req.TargetID == 0 || req.SourceID == 0 {
		http.Error(w, `{"error":"Both target_id and source_id are required"}`, http.StatusBadRequest)
		return
	}
	if req.TargetID == req.SourceID {
		http.Error(w, `{"error":"Cannot merge a user with themselves"}`, http.StatusBadRequest)
		return
	}

	callerID := middleware.GetUserIDFromContext(r)
	if req.TargetID == callerID || req.SourceID == callerID {
		http.Error(w, `{"error":"Cannot merge your own account"}`, http.StatusBadRequest)
		return
	}

	var target, source entity.User
	if err := database.Connector.Preload("Belts").Preload("Competitions").Preload("Licenses").Preload("QuizResults").
		First(&target, req.TargetID).Error; err != nil {
		http.Error(w, `{"error":"Target user not found"}`, http.StatusNotFound)
		return
	}
	if err := database.Connector.Preload("Belts").Preload("Competitions").Preload("Licenses").Preload("QuizResults").
		First(&source, req.SourceID).Error; err != nil {
		http.Error(w, `{"error":"Source user not found"}`, http.StatusNotFound)
		return
	}

	// Profile: target name + photo always win; fill blank fields from source
	updates := map[string]interface{}{}
	if target.Bio == "" && source.Bio != "" {
		updates["bio"] = source.Bio
	}
	if target.BirthDate == "" && source.BirthDate != "" {
		updates["birth_date"] = source.BirthDate
	}
	if target.Gender == "" && source.Gender != "" {
		updates["gender"] = source.Gender
	}
	if target.ClubID == nil && source.ClubID != nil {
		updates["club_id"] = *source.ClubID
		updates["club_status"] = source.ClubStatus
	}
	if len(updates) > 0 {
		database.Connector.Model(&entity.User{}).Where("id = ?", target.ID).Updates(updates)
	}

	// Build set of chosen belt/competition IDs for quick lookup
	keepBelts := map[uint]bool{}
	for _, id := range req.KeepBeltIDs {
		keepBelts[id] = true
	}
	keepComps := map[uint]bool{}
	for _, id := range req.KeepCompIDs {
		keepComps[id] = true
	}

	// Move chosen source belts to target, delete the rest
	for _, b := range source.Belts {
		if keepBelts[b.ID] {
			database.Connector.Model(&entity.Belt{}).Where("id = ?", b.ID).Update("user_id", target.ID)
		}
	}
	// Delete unchosen target belts
	for _, b := range target.Belts {
		if !keepBelts[b.ID] {
			database.Connector.Where("id = ?", b.ID).Delete(&entity.Belt{})
		}
	}

	// Move chosen source competitions to target, delete the rest
	for _, c := range source.Competitions {
		if keepComps[c.ID] {
			database.Connector.Model(&entity.Competition{}).Where("id = ?", c.ID).Update("user_id", target.ID)
		}
	}
	// Delete unchosen target competitions
	for _, c := range target.Competitions {
		if !keepComps[c.ID] {
			database.Connector.Where("id = ?", c.ID).Delete(&entity.Competition{})
		}
	}

	// Licenses: keep all unique (by name + issued_at)
	existingLics := map[string]bool{}
	for _, l := range target.Licenses {
		existingLics[l.Name+"|"+l.IssuedAt] = true
	}
	for _, l := range source.Licenses {
		if !existingLics[l.Name+"|"+l.IssuedAt] {
			database.Connector.Model(&entity.License{}).Where("id = ?", l.ID).Update("user_id", target.ID)
		}
	}

	// Transfer all quiz results
	database.Connector.Model(&entity.QuizResult{}).Where("user_id = ?", source.ID).Update("user_id", target.ID)

	// Transfer coach-student relationships (avoid duplicates)
	var sourceCSRecords []entity.CoachStudent
	database.Connector.Where("student_id = ? OR coach_id = ?", source.ID, source.ID).Find(&sourceCSRecords)
	for _, cs := range sourceCSRecords {
		newCoachID := cs.CoachID
		newStudentID := cs.StudentID
		if cs.StudentID == source.ID {
			newStudentID = target.ID
		}
		if cs.CoachID == source.ID {
			newCoachID = target.ID
		}
		var count int
		database.Connector.Model(&entity.CoachStudent{}).
			Where("coach_id = ? AND student_id = ?", newCoachID, newStudentID).Count(&count)
		if count == 0 {
			database.Connector.Model(&entity.CoachStudent{}).Where("id = ?", cs.ID).
				Updates(map[string]interface{}{"coach_id": newCoachID, "student_id": newStudentID})
		}
	}

	// Write audit log
	var caller entity.User
	database.Connector.First(&caller, callerID)
	details := fmt.Sprintf(
		"Kept belt IDs: %v, kept competition IDs: %v. Source email: %s",
		req.KeepBeltIDs, req.KeepCompIDs, source.Email,
	)
	database.Connector.Create(&entity.MergeLog{
		AdminID:    callerID,
		AdminName:  caller.Name,
		TargetID:   target.ID,
		TargetName: target.Name,
		SourceID:   source.ID,
		SourceName: source.Name,
		Details:    details,
	})

	// Delete source user and any remaining orphan data
	database.Connector.Where("user_id = ?", source.ID).Delete(&entity.Belt{})
	database.Connector.Where("user_id = ?", source.ID).Delete(&entity.Competition{})
	database.Connector.Where("user_id = ?", source.ID).Delete(&entity.License{})
	database.Connector.Where("user_id = ?", source.ID).Delete(&entity.QuizResult{})
	database.Connector.Where("coach_id = ? OR student_id = ?", source.ID, source.ID).Delete(&entity.CoachStudent{})
	database.Connector.Where("id = ?", source.ID).Delete(&entity.User{})

	// Return the merged user
	var merged entity.User
	database.Connector.Preload("Belts").Preload("Competitions").Preload("Licenses").Preload("QuizResults").Preload("Club").
		First(&merged, target.ID)
	merged.HasPassword = merged.PasswordHash != ""

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(merged)
}

func AdminInviteToClub(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID uint `json:"user_id"`
		ClubID uint `json:"club_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if req.UserID == 0 || req.ClubID == 0 {
		http.Error(w, `{"error":"user_id and club_id are required"}`, http.StatusBadRequest)
		return
	}

	var user entity.User
	if err := database.Connector.First(&user, req.UserID).Error; err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}

	var club entity.Club
	if err := database.Connector.First(&club, req.ClubID).Error; err != nil {
		http.Error(w, `{"error":"Club not found"}`, http.StatusNotFound)
		return
	}

	if user.Email == "" {
		http.Error(w, `{"error":"User has no email address"}`, http.StatusBadRequest)
		return
	}
	if user.Role == "admin" {
		http.Error(w, `{"error":"Admins run JudoQuiz and don't belong to a club"}`, http.StatusBadRequest)
		return
	}

	adminID := middleware.GetUserIDFromContext(r)

	// Store clubID:adminID in Data field
	token := email.GenerateToken()
	vt := entity.VerificationToken{
		Email:     user.Email,
		Token:     token,
		Purpose:   "club-invite",
		Data:      fmt.Sprintf("%d:%d", req.ClubID, adminID),
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour),
	}
	database.Connector.Create(&vt)

	frontendURL := os.Getenv("FRONTEND_URL")
	acceptLink := fmt.Sprintf("%s/accept-club-invite?token=%s&action=accept", frontendURL, token)
	denyLink := fmt.Sprintf("%s/accept-club-invite?token=%s&action=deny", frontendURL, token)
	email.SendClubInvite(user.Email, club.Name, acceptLink, denyLink)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"status":    "Invite sent",
		"club_name": club.Name,
		"user_name": user.Name,
	})
}

func AcceptClubInvite(w http.ResponseWriter, r *http.Request) {
	tokenStr := r.URL.Query().Get("token")
	action := r.URL.Query().Get("action")
	if tokenStr == "" {
		http.Error(w, `{"error":"Token is required"}`, http.StatusBadRequest)
		return
	}
	if action == "" {
		action = "accept"
	}

	var vt entity.VerificationToken
	if err := database.Connector.Where("token = ? AND purpose = ? AND used = ?", tokenStr, "club-invite", false).First(&vt).Error; err != nil {
		http.Error(w, `{"error":"Invalid or expired invite"}`, http.StatusBadRequest)
		return
	}

	if time.Now().After(vt.ExpiresAt) {
		http.Error(w, `{"error":"Invite has expired"}`, http.StatusBadRequest)
		return
	}

	// Parse clubID:adminID from Data
	parts := strings.SplitN(vt.Data, ":", 2)
	if len(parts) < 1 {
		http.Error(w, `{"error":"Invalid invite data"}`, http.StatusInternalServerError)
		return
	}

	clubID, err := strconv.ParseUint(parts[0], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid invite data"}`, http.StatusInternalServerError)
		return
	}

	var adminID uint64
	if len(parts) == 2 {
		adminID, _ = strconv.ParseUint(parts[1], 10, 64)
	}

	// Find user and club
	var user entity.User
	if err := database.Connector.Where("email = ?", vt.Email).First(&user).Error; err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}

	var club entity.Club
	database.Connector.First(&club, clubID)

	// Mark token as used
	database.Connector.Model(&vt).Update("used", true)

	// Find admin for notification
	var admin entity.User
	if adminID > 0 {
		database.Connector.First(&admin, adminID)
	}

	if action == "deny" {
		// Notify admin about denial
		if admin.Email != "" {
			email.SendNotification(admin.Email,
				fmt.Sprintf("JudoQuiz - %s declined club invitation", user.Name),
				fmt.Sprintf("%s (%s) has declined the invitation to join %s.", user.Name, user.Email, club.Name),
			)
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "Invitation declined"})
		return
	}

	// Accept: assign user to club
	cid := uint(clubID)
	database.Connector.Model(&entity.User{}).Where("id = ?", user.ID).Updates(map[string]interface{}{
		"club_id":     cid,
		"club_status": "approved",
	})

	// Notify admin about acceptance
	if admin.Email != "" {
		email.SendNotification(admin.Email,
			fmt.Sprintf("JudoQuiz - %s accepted club invitation", user.Name),
			fmt.Sprintf("%s (%s) has accepted the invitation and joined %s.", user.Name, user.Email, club.Name),
		)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "Club joined successfully"})
}

func UpdateUserClub(w http.ResponseWriter, r *http.Request) {
	targetID, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid user ID"}`, http.StatusBadRequest)
		return
	}

	var req struct {
		ClubID *uint `json:"club_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	var target entity.User
	if database.Connector.First(&target, targetID).Error != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}
	if target.Role == "admin" && req.ClubID != nil {
		http.Error(w, `{"error":"Admins run JudoQuiz and don't belong to a club"}`, http.StatusBadRequest)
		return
	}

	database.Connector.Model(&entity.User{}).Where("id = ?", targetID).Updates(map[string]interface{}{
		"club_id":     req.ClubID,
		"club_status": "",
	})

	var user entity.User
	database.Connector.Preload("Club").First(&user, targetID)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(user)
}
