package controllers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"main/database"
	"main/email"
	"main/entity"
	"main/middleware"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gorilla/mux"
)

// A new club is private until a JudoQuiz admin approves it. Until then it is
// left out of the club lists people join from and its TV slideshow link does
// not resolve. A student who applies for a club gets no coach powers either:
// the coach routes trust every coach to see and change other clubs' students,
// so the role is only handed out in ApproveClub, after the admin has looked.

const (
	maxClubNameLen  = 100
	maxClubCityLen  = 100
	maxClubNotesLen = 1000
)

// clubApplicationInput is the club part of a sign-up or apply request.
type clubApplicationInput struct {
	Name  string `json:"club_name"`
	City  string `json:"club_city"`
	Notes string `json:"club_notes"`
}

// normalize cleans the fields in place and returns a message for the user, or
// "" when the application is acceptable.
func (in *clubApplicationInput) normalize() string {
	// Collapsing whitespace also keeps line breaks out of the email subject.
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.City = strings.Join(strings.Fields(in.City), " ")
	in.Notes = strings.TrimSpace(in.Notes)

	switch {
	case in.Name == "":
		return "Club name is required"
	case utf8.RuneCountInString(in.Name) > maxClubNameLen:
		return "Club name is too long"
	case utf8.RuneCountInString(in.City) > maxClubCityLen:
		return "City is too long"
	case utf8.RuneCountInString(in.Notes) > maxClubNotesLen:
		return "The note is too long (max 1000 characters)"
	}
	for _, s := range []string{in.Name, in.City} {
		if strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return "Club name and city can't contain control characters"
		}
	}
	for _, r := range in.Notes {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return "The note contains characters that aren't allowed"
		}
	}
	return ""
}

func newTVToken() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	return hex.EncodeToString(buf)
}

// newClubRecord builds an unsaved club with its TV token already set, so a club
// never sits in the table with an empty token waiting for the startup backfill.
func newClubRecord(name, status string) entity.Club {
	return entity.Club{Name: name, Status: status, TVToken: newTVToken()}
}

// clubNameTaken reports whether another club already uses the name. Two clubs
// with the same name would be indistinguishable in the list people join from.
// Rejected applications don't count, and neither does the applicant's own open
// application, so submitting the form twice isn't an error.
func clubNameTaken(name string, applicantID uint) bool {
	var n int
	database.Connector.Model(&entity.Club{}).
		Where("LOWER(name) = LOWER(?) AND status <> ? AND (applicant_id IS NULL OR applicant_id <> ?)",
			name, entity.ClubStatusRejected, applicantID).
		Count(&n)
	return n > 0
}

// clubIsApproved reports whether a club exists and is public.
func clubIsApproved(clubID uint) bool {
	var n int
	database.Connector.Model(&entity.Club{}).
		Where("id = ? AND status = ?", clubID, entity.ClubStatusApproved).Count(&n)
	return n > 0
}

// saveClubApplication stores a pending club for the applicant. If they already
// have one waiting it is updated instead of duplicated, so a retry after a
// failed verification email, or a double submit, leaves a single application.
// created is false when an existing application was updated; callers use it to
// tell the admins about a new application only once, not on every edit.
func saveClubApplication(applicantID uint, in clubApplicationInput) (club entity.Club, created bool, err error) {
	now := time.Now()

	if database.Connector.
		Where("applicant_id = ? AND status = ?", applicantID, entity.ClubStatusPending).
		First(&club).Error == nil {
		err = database.Connector.Model(&club).Updates(map[string]interface{}{
			"name":  in.Name,
			"city":  in.City,
			"notes": in.Notes,
		}).Error
		club.Name, club.City, club.Notes = in.Name, in.City, in.Notes
		return club, false, err
	}

	club = newClubRecord(in.Name, entity.ClubStatusPending)
	club.City = in.City
	club.Notes = in.Notes
	club.ApplicantID = &applicantID
	club.AppliedAt = &now
	err = database.Connector.Create(&club).Error
	return club, true, err
}

// adminRecipients are the addresses told about new applications: every admin
// account plus ADMIN_EMAIL, without duplicates.
func adminRecipients() []string {
	seen := map[string]bool{}
	var out []string
	add := func(addr string) {
		addr = strings.ToLower(strings.TrimSpace(addr))
		if addr != "" && !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}

	add(os.Getenv("ADMIN_EMAIL"))
	var admins []entity.User
	database.Connector.Where("role = ? AND email <> ''", "admin").Find(&admins)
	for _, a := range admins {
		add(a.Email)
	}
	return out
}

// notifyAdminsOfClub emails the admins that a club is waiting. It is meant to
// run in a goroutine: a slow mail server must not hold up the request.
func notifyAdminsOfClub(club entity.Club, applicant entity.User) {
	to := adminRecipients()
	if len(to) == 0 {
		log.Printf("Club %q is awaiting approval but there is no admin address to tell", club.Name)
		return
	}
	link := getFrontendURL() + "/account?tab=admin"
	for _, addr := range to {
		// SendClubApplication logs its own failures.
		email.SendClubApplication(addr, club.Name, club.City, club.Notes, applicant.Name, applicant.Email, link)
	}
}

// attachClubApplication fills user.ClubApplication when the user's latest club
// application is still open or was turned down. Once it is approved they are a
// member and user.Club says everything.
func attachClubApplication(user *entity.User) {
	if user.Role != "student" {
		return
	}
	var club entity.Club
	if database.Connector.Where("applicant_id = ?", user.ID).Order("id DESC").First(&club).Error != nil {
		return
	}
	if club.Status == entity.ClubStatusApproved {
		return
	}
	if user.ClubID != nil && *user.ClubID == club.ID {
		return
	}
	user.ClubApplication = &club
}

// ApplyForClub lets a signed-in student apply to start a club. The sign-up
// form does the same for people without an account yet (see Register).
func ApplyForClub(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserIDFromContext(r)

	var user entity.User
	if err := database.Connector.First(&user, userID).Error; err != nil {
		http.Error(w, `{"error":"User not found"}`, http.StatusNotFound)
		return
	}
	if user.Role != "student" {
		http.Error(w, `{"error":"Coaches and admins create clubs from their account instead"}`, http.StatusForbidden)
		return
	}

	var in clubApplicationInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, `{"error":"Invalid JSON"}`, http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	if msg := in.normalize(); msg != "" {
		http.Error(w, `{"error":"`+msg+`"}`, http.StatusBadRequest)
		return
	}
	if clubNameTaken(in.Name, user.ID) {
		http.Error(w, `{"error":"A club with that name already exists. If you train there, join it from your profile instead."}`, http.StatusConflict)
		return
	}

	club, created, err := saveClubApplication(user.ID, in)
	if err != nil {
		http.Error(w, `{"error":"Failed to save the application"}`, http.StatusInternalServerError)
		return
	}
	if created {
		go notifyAdminsOfClub(club, user)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "pending", "club": club})
}

// publicClub is all that the club lists people join from reveal about a club.
// It is deliberately not entity.Club, which carries the TV token.
type publicClub struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
	City string `json:"city,omitempty"`
}

// writeApprovedClubs answers a club-list request with approved clubs only.
func writeApprovedClubs(w http.ResponseWriter) {
	clubs := []publicClub{}
	database.Connector.Table("clubs").
		Select("id, name, COALESCE(city, '') AS city").
		Where("status = ?", entity.ClubStatusApproved).
		Scan(&clubs)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(clubs)
}

// clubApplicationView is one row of the admin review queue.
type clubApplicationView struct {
	ID             uint       `json:"id"`
	Name           string     `json:"name"`
	City           string     `json:"city,omitempty"`
	Notes          string     `json:"notes,omitempty"`
	AppliedAt      *time.Time `json:"applied_at,omitempty"`
	ApplicantID    uint       `json:"applicant_id"`
	ApplicantName  string     `json:"applicant_name"`
	ApplicantEmail string     `json:"applicant_email"`
}

// GetClubApplications lists clubs waiting for review, oldest first. Applicants
// who haven't confirmed their email are left out: nobody has shown that the
// address is theirs, and approving would mail a stranger.
func GetClubApplications(w http.ResponseWriter, r *http.Request) {
	apps := []clubApplicationView{}
	database.Connector.Raw(`
		SELECT c.id, c.name, COALESCE(c.city, '') AS city, COALESCE(c.notes, '') AS notes, c.applied_at,
			u.id AS applicant_id, u.name AS applicant_name, COALESCE(u.email, '') AS applicant_email
		FROM clubs c
		JOIN users u ON u.id = c.applicant_id
		WHERE c.status = ? AND u.email_verified = 1
		ORDER BY c.applied_at ASC, c.id ASC
	`, entity.ClubStatusPending).Scan(&apps)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(apps)
}

func loadClubFromPath(w http.ResponseWriter, r *http.Request) (entity.Club, bool) {
	var club entity.Club
	id, err := strconv.ParseUint(mux.Vars(r)["id"], 10, 64)
	if err != nil {
		http.Error(w, `{"error":"Invalid club ID"}`, http.StatusBadRequest)
		return club, false
	}
	if database.Connector.First(&club, id).Error != nil {
		http.Error(w, `{"error":"Club not found"}`, http.StatusNotFound)
		return club, false
	}
	return club, true
}

func writeClubStatus(w http.ResponseWriter, status string) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": status})
}

// ApproveClub makes a club public and, for a student's application, makes the
// applicant the coach of it.
func ApproveClub(w http.ResponseWriter, r *http.Request) {
	club, ok := loadClubFromPath(w, r)
	if !ok {
		return
	}
	if club.Status == entity.ClubStatusApproved {
		writeClubStatus(w, entity.ClubStatusApproved)
		return
	}

	var applicant entity.User
	hasApplicant := club.ApplicantID != nil && database.Connector.First(&applicant, *club.ApplicantID).Error == nil
	if hasApplicant && !applicant.EmailVerified {
		http.Error(w, `{"error":"The applicant hasn't verified their email yet"}`, http.StatusConflict)
		return
	}

	tx := database.Connector.Begin()
	if err := tx.Model(&entity.Club{}).Where("id = ?", club.ID).Update("status", entity.ClubStatusApproved).Error; err != nil {
		tx.Rollback()
		http.Error(w, `{"error":"Failed to approve club"}`, http.StatusInternalServerError)
		return
	}
	// A coach who created the club is already its member; only a student's
	// application needs the promotion.
	if hasApplicant && applicant.Role == "student" {
		if err := tx.Model(&entity.User{}).Where("id = ?", applicant.ID).Updates(map[string]interface{}{
			"role":        "coach",
			"club_id":     club.ID,
			"club_status": "approved",
		}).Error; err != nil {
			tx.Rollback()
			http.Error(w, `{"error":"Failed to approve club"}`, http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit().Error; err != nil {
		http.Error(w, `{"error":"Failed to approve club"}`, http.StatusInternalServerError)
		return
	}

	if hasApplicant && applicant.Email != "" {
		go email.SendClubDecision(applicant.Email, club.Name, true, getFrontendURL()+"/login")
	}
	writeClubStatus(w, entity.ClubStatusApproved)
}

// RejectClub turns an application down. The club stays private and the
// applicant keeps their ordinary account, so they can apply again.
func RejectClub(w http.ResponseWriter, r *http.Request) {
	club, ok := loadClubFromPath(w, r)
	if !ok {
		return
	}
	switch club.Status {
	case entity.ClubStatusRejected:
		writeClubStatus(w, entity.ClubStatusRejected)
		return
	case entity.ClubStatusApproved:
		http.Error(w, `{"error":"This club is already approved. Delete it instead."}`, http.StatusConflict)
		return
	}

	if err := database.Connector.Model(&entity.Club{}).Where("id = ?", club.ID).
		Update("status", entity.ClubStatusRejected).Error; err != nil {
		http.Error(w, `{"error":"Failed to reject club"}`, http.StatusInternalServerError)
		return
	}

	var applicant entity.User
	if club.ApplicantID != nil &&
		database.Connector.First(&applicant, *club.ApplicantID).Error == nil &&
		applicant.Email != "" {
		go email.SendClubDecision(applicant.Email, club.Name, false, "")
	}
	writeClubStatus(w, entity.ClubStatusRejected)
}
