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
// not resolve, but the person who started it can already use it: they become
// its coach (startClubForApplicant) and can add students, competitions and
// events. Approval only decides whether the club is public.
//
// Only a signed-in user whose email is confirmed can start a club
// (requireVerifiedEmail). There is deliberately no way to do it anonymously, for
// instance from the open sign-up endpoint: bots filled the review queue that way.
//
// That is safe because every /coach handler keeps a coach inside their own club
// (coachscope.go) and the mail a coach can trigger is capped while the club is
// unapproved (InviteStudent). Anything new under /coach must keep that true.

const (
	maxClubNameLen  = 100
	maxClubCityLen  = 100
	maxClubNotesLen = 1000
)

// clubApplicationInput is the club part of an apply request.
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

// hasPendingClub reports whether the user already has a club waiting for review.
func hasPendingClub(userID uint) bool {
	var n int
	database.Connector.Model(&entity.Club{}).
		Where("applicant_id = ? AND status = ?", userID, entity.ClubStatusPending).Count(&n)
	return n > 0
}

// requireVerifiedEmail answers the request itself, and returns false, unless the
// user has confirmed their email address. Signing in already needs that, but the
// rule is "only a verified user can create a club", so it is enforced where the
// club is created and doesn't rest on how the session was obtained.
func requireVerifiedEmail(w http.ResponseWriter, userID uint) bool {
	var n int
	database.Connector.Model(&entity.User{}).Where("id = ? AND email_verified = ?", userID, true).Count(&n)
	if n == 0 {
		http.Error(w, `{"error":"Confirm your email address before creating a club."}`, http.StatusForbidden)
		return false
	}
	return true
}

// vetNewClubName checks the name of a club that a coach or admin is creating
// from inside their account, and answers the request itself when it isn't
// acceptable. A coach may have one club waiting for review at a time and can't
// reuse a name that is taken: every such club emails the admins, and anyone can
// become a coach, so without a limit one account could fill the review queue.
// Admins are the ones who review, so they skip the email and limit checks.
func vetNewClubName(w http.ResponseWriter, userID uint, role, raw string) (string, bool) {
	in := clubApplicationInput{Name: raw}
	if msg := in.normalize(); msg != "" {
		http.Error(w, `{"error":"`+msg+`"}`, http.StatusBadRequest)
		return "", false
	}
	if role == "admin" {
		return in.Name, true
	}
	if !requireVerifiedEmail(w, userID) {
		return "", false
	}
	if hasPendingClub(userID) {
		http.Error(w, `{"error":"You already have a club waiting for approval."}`, http.StatusConflict)
		return "", false
	}
	if clubNameTaken(in.Name, userID) {
		http.Error(w, `{"error":"A club with that name already exists"}`, http.StatusConflict)
		return "", false
	}
	return in.Name, true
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

// startClubForApplicant makes a student the coach of the club they applied for,
// and a member of it, so they can start filling it in before the admin has
// reviewed it. It returns false when they have no open application or aren't a
// student (coaches and admins keep the role and club they have).
//
// Callers must only use it for someone who has proven they own their email:
// either they just verified it or they are already signed in. Register takes
// over an existing unverified student account, so doing this at sign-up would
// let anyone pull another person's student record into a club of their own by
// typing that person's address. (Sign-up no longer takes a club at all; the
// verification route only completes applications made before that changed.)
func startClubForApplicant(userID uint) (club entity.Club, started bool) {
	if database.Connector.
		Where("applicant_id = ? AND status = ?", userID, entity.ClubStatusPending).
		Order("id DESC").First(&club).Error != nil {
		return club, false
	}
	res := database.Connector.Model(&entity.User{}).
		Where("id = ? AND role = ?", userID, "student").
		Updates(map[string]interface{}{
			"role":        "coach",
			"club_id":     club.ID,
			"club_status": "approved",
		})
	return club, res.Error == nil && res.RowsAffected > 0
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

// ApplyForClub lets a signed-in student with a confirmed email start a club.
// There is no anonymous route: Register refuses club details.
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
	if !user.EmailVerified {
		http.Error(w, `{"error":"Confirm your email address before creating a club."}`, http.StatusForbidden)
		return
	}
	// Starting a club makes them a member of it, which would silently take them
	// out of the club they train in now. A waiting join request is fine to drop.
	if user.ClubID != nil && user.ClubStatus == "approved" {
		http.Error(w, `{"error":"You are already a member of a club. Leave it from your profile before registering a new one."}`, http.StatusConflict)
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

	// They are signed in, so their email is already confirmed: they can start
	// using the club now. Their token still says "student", so hand back a new
	// one with the coach role instead of making them sign in again.
	if _, started := startClubForApplicant(user.ID); !started {
		http.Error(w, `{"error":"Failed to set up the club"}`, http.StatusInternalServerError)
		return
	}
	token, err := middleware.ReissueToken(r, user.ID, "coach")
	if err != nil {
		http.Error(w, `{"error":"Failed to refresh your session"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "pending", "club": club, "token": token})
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

// clubDetailView is what an admin sees when they open a club in the Clubs list:
// the application, who made it and who is in the club now. The review queue
// only holds applicants who confirmed their email, so this is also the only
// place an admin can find out who is behind a club that is still waiting for one.
type clubDetailView struct {
	ID        uint             `json:"id"`
	Name      string           `json:"name"`
	City      string           `json:"city,omitempty"`
	Notes     string           `json:"notes,omitempty"`
	Status    string           `json:"status"`
	AppliedAt *time.Time       `json:"applied_at,omitempty"`
	Applicant *clubApplicant   `json:"applicant,omitempty"` // nil: made by an admin, or the account is gone
	Members   []clubMemberView `json:"members"`
}

type clubApplicant struct {
	ID            uint       `json:"id"`
	Name          string     `json:"name"`
	Email         string     `json:"email"`
	Role          string     `json:"role"`
	EmailVerified bool       `json:"email_verified"`
	CreatedAt     time.Time  `json:"created_at"`
	LastLoginAt   *time.Time `json:"last_login_at,omitempty"`
}

type clubMemberView struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
	// Pending: asked to join and not yet accepted by a coach.
	Pending bool `json:"pending,omitempty"`
}

// GetClubDetails (admin) describes one club, whatever its status.
func GetClubDetails(w http.ResponseWriter, r *http.Request) {
	club, ok := loadClubFromPath(w, r)
	if !ok {
		return
	}

	view := clubDetailView{
		ID:        club.ID,
		Name:      club.Name,
		City:      club.City,
		Notes:     club.Notes,
		Status:    club.Status,
		AppliedAt: club.AppliedAt,
		Members:   []clubMemberView{},
	}

	if club.ApplicantID != nil {
		var u entity.User
		if database.Connector.First(&u, *club.ApplicantID).Error == nil {
			view.Applicant = &clubApplicant{
				ID:            u.ID,
				Name:          u.Name,
				Email:         u.Email,
				Role:          u.Role,
				EmailVerified: u.EmailVerified,
				CreatedAt:     u.CreatedAt,
				LastLoginAt:   u.LastLoginAt,
			}
		}
	}

	// The same people the Clubs list counts as members: everyone pointing at the
	// club, including a student whose request to join is still open.
	var members []entity.User
	database.Connector.Select("id, name, role, club_status").
		Where("club_id = ?", club.ID).Order("role ASC, name ASC").Find(&members)
	for _, m := range members {
		view.Members = append(view.Members, clubMemberView{
			ID: m.ID, Name: m.Name, Role: m.Role, Pending: m.ClubStatus == "pending",
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(view)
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

// ApproveClub makes a club public: it joins the club lists and its TV slideshow
// link starts to work. The applicant is normally the coach already. The one
// exception is an application made while the role still waited for approval, so
// a student who is still waiting gets the role now.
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
	// Applicants are made coach as soon as their email is confirmed, so this only
	// catches a student who applied before that was the rule.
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
		go email.SendClubDecision(applicant.Email, club.Name, true, getFrontendURL()+"/account")
	}
	writeClubStatus(w, entity.ClubStatusApproved)
}

// RejectClub turns an application down. The club is never listed and its TV
// link never opens, but the applicant keeps the club and whatever they have put
// in it: rejecting is about the public list, not about taking their work away.
// An admin who wants a spam applicant gone deletes the user from the Users list.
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
