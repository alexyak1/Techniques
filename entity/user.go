package entity

import "time"

// A club is public only once a JudoQuiz admin has approved it. Clubs that
// existed before approval was introduced default to approved.
const (
	ClubStatusPending  = "pending"
	ClubStatusApproved = "approved"
	ClubStatusRejected = "rejected"
)

type Club struct {
	ID      uint   `json:"id" gorm:"primary_key;auto_increment"`
	Name    string `json:"name" gorm:"not null;size:255"`
	TVToken string `json:"tv_token,omitempty" gorm:"size:64;unique_index"`
	Status  string `json:"status" gorm:"size:20;default:'approved'"`
	City    string `json:"city,omitempty" gorm:"size:100"`

	// Application details, shown only to JudoQuiz admins (see
	// GetClubApplications). They stay out of the JSON so the club object that
	// members and club lists receive never carries them.
	Notes       string     `json:"-" gorm:"type:text"`
	ApplicantID *uint      `json:"-"`
	AppliedAt   *time.Time `json:"-"`
}

type User struct {
	ID           uint      `json:"id" gorm:"primary_key;auto_increment"`
	Email        string    `json:"email,omitempty" gorm:"size:255"`
	PasswordHash string    `json:"-" gorm:"size:255"`
	HasPassword  bool      `json:"has_password" gorm:"-"`
	Name         string    `json:"name" gorm:"not null;size:255"`
	Bio          string    `json:"bio,omitempty"`
	PhotoURL     string    `json:"photo_url,omitempty" gorm:"size:512"`
	BirthDate    string    `json:"birth_date,omitempty" gorm:"size:10"`
	Gender       string    `json:"gender,omitempty" gorm:"size:10"`
	Role          string    `json:"role" gorm:"not null;default:'student';size:20"`
	EmailVerified bool     `json:"email_verified" gorm:"default:false"`
	ClubID       *uint     `json:"club_id,omitempty"`
	ClubStatus   string    `json:"club_status,omitempty" gorm:"size:20"`
	Club         *Club     `json:"club,omitempty" gorm:"foreignkey:ClubID"`
	// The user's own club application while it is pending or was rejected.
	// Filled in by GetMe, not stored on the user row.
	ClubApplication *Club  `json:"club_application,omitempty" gorm:"-"`
	LastLoginAt  *time.Time `json:"last_login_at,omitempty"`
	LastSeenAt   *time.Time `json:"last_seen_at,omitempty" gorm:"index"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Belts        []Belt         `json:"belts,omitempty" gorm:"foreignkey:UserID"`
	Competitions []Competition  `json:"competitions,omitempty" gorm:"foreignkey:UserID"`
	QuizResults  []QuizResult   `json:"quiz_results,omitempty" gorm:"foreignkey:UserID"`
	Licenses     []License      `json:"licenses,omitempty" gorm:"foreignkey:UserID"`
}

type Belt struct {
	ID             uint   `json:"id" gorm:"primary_key;auto_increment"`
	UserID         uint   `json:"user_id" gorm:"not null"`
	Color          string `json:"color" gorm:"not null;size:20"`
	// Which dan a black belt is (1 = shodan). 0 means not stated, and is always
	// 0 on every other colour. Each dan grade is its own belt row with its own
	// graduation date, which is what the time to the next dan is counted from.
	Dan            int    `json:"dan,omitempty" gorm:"not null;default:0"`
	GraduationDate string `json:"graduation_date" gorm:"not null;size:10"`
	ExaminerID     *uint  `json:"examiner_id,omitempty"`
	ExaminerName   string `json:"examiner_name,omitempty" gorm:"size:255"`
}

type Competition struct {
	ID       uint   `json:"id" gorm:"primary_key;auto_increment"`
	UserID   uint   `json:"user_id" gorm:"not null"`
	ClubID   *uint  `json:"club_id,omitempty"`
	Name     string `json:"name" gorm:"not null;size:255"`
	Date     string `json:"date" gorm:"not null;size:50"`
	Link     string `json:"link,omitempty" gorm:"size:512"`
	Result   string `json:"result" gorm:"not null;size:20"`
	Category    string `json:"category,omitempty" gorm:"size:20"`
	WeightClass string `json:"weight_class,omitempty" gorm:"size:20"`
	Deleted     bool   `json:"deleted" gorm:"default:false"`
}

type QuizResult struct {
	ID             uint      `json:"id" gorm:"primary_key;auto_increment"`
	UserID         uint      `json:"user_id" gorm:"not null"`
	Belt           string    `json:"belt" gorm:"not null;size:20"`
	TotalQuestions int       `json:"total_questions" gorm:"not null"`
	CorrectAnswers int       `json:"correct_answers" gorm:"not null"`
	CreatedAt      time.Time `json:"created_at"`
}

type VerificationToken struct {
	ID        uint      `json:"id" gorm:"primary_key;auto_increment"`
	Email     string    `json:"email" gorm:"not null;size:255"`
	Token     string    `json:"token" gorm:"not null;size:64;index"`
	Purpose   string    `json:"purpose" gorm:"not null;size:20"`
	Data      string    `json:"data,omitempty" gorm:"type:text"`
	ExpiresAt time.Time `json:"expires_at" gorm:"not null"`
	Used      bool      `json:"used" gorm:"default:false"`
}

type License struct {
	ID        uint   `json:"id" gorm:"primary_key;auto_increment"`
	UserID    uint   `json:"user_id" gorm:"not null"`
	Name      string `json:"name" gorm:"not null;size:255"`
	IssuedAt  string `json:"issued_at" gorm:"not null;size:10"`
	ExpiresAt string `json:"expires_at,omitempty" gorm:"size:10"`
}

type MergeLog struct {
	ID         uint      `json:"id" gorm:"primary_key;auto_increment"`
	AdminID    uint      `json:"admin_id" gorm:"not null"`
	AdminName  string    `json:"admin_name" gorm:"not null;size:255"`
	TargetID   uint      `json:"target_id" gorm:"not null"`
	TargetName string    `json:"target_name" gorm:"not null;size:255"`
	SourceID   uint      `json:"source_id" gorm:"not null"`
	SourceName string    `json:"source_name" gorm:"not null;size:255"`
	Details    string    `json:"details" gorm:"type:text"`
	CreatedAt  time.Time `json:"created_at"`
}

type CoachStudent struct {
	ID        uint `json:"id" gorm:"primary_key;auto_increment"`
	CoachID   uint `json:"coach_id" gorm:"not null;unique_index:idx_coach_student"`
	StudentID uint `json:"student_id" gorm:"not null;unique_index:idx_coach_student"`
}

type CompetitionPhoto struct {
	ID              uint       `json:"id" gorm:"primary_key;auto_increment"`
	CompetitionID   uint       `json:"competition_id" gorm:"not null;index"`
	ClubID          *uint      `json:"club_id,omitempty" gorm:"index"`
	UploadedByID    uint       `json:"uploaded_by_id" gorm:"not null"`
	UploaderName    string     `json:"uploader_name,omitempty" gorm:"-"`
	CompetitionName string     `json:"competition_name,omitempty" gorm:"-"`
	CompetitionDate string     `json:"competition_date,omitempty" gorm:"-"`
	URL             string     `json:"url" gorm:"not null;size:512"`
	Status          string     `json:"status" gorm:"not null;size:20;index"`
	CreatedAt       time.Time  `json:"created_at"`
	ApprovedAt      *time.Time `json:"approved_at,omitempty"`
	ApprovedByID    *uint      `json:"approved_by_id,omitempty"`
}
