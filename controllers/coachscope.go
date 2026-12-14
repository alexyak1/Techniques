package controllers

import (
	"main/database"
	"main/entity"
	"main/middleware"
	"net/http"
	"strconv"
)

// Object-level authorization for the /coach routes.
//
// RequireRole("coach", "admin") only says the caller is a coach. It does not
// say whose students, competitions or licences they may touch, and most of the
// handlers took an id from the URL and acted on it for anyone. That was
// tolerable while an admin vetted every coach by hand. Since new clubs can
// apply on their own, an approved coach is a stranger the admin has judged by
// a club name, so every handler has to keep that coach inside their own club.
//
// The rule is the one GetStudentProfile already used: a coach may act on
// people in their own approved club, or ones explicitly assigned to them.
// Admins may act on anyone. Admin accounts are never reachable by a coach.

// sameClub reports whether the user belongs to the given club.
func sameClub(clubID *uint, u *entity.User) bool {
	return clubID != nil && u.ClubID != nil && *clubID == *u.ClubID
}

// canManageUser reports whether the caller may act on the user through the
// /coach routes.
func canManageUser(r *http.Request, targetID uint) bool {
	if middleware.GetUserRoleFromContext(r) == "admin" {
		return true
	}
	coachID := middleware.GetUserIDFromContext(r)
	if targetID == coachID {
		return true
	}

	var target entity.User
	if database.Connector.First(&target, targetID).Error != nil || target.Role == "admin" {
		return false
	}
	if sameClub(getCoachClubID(coachID), &target) {
		return true
	}
	var link entity.CoachStudent
	return database.Connector.Where("coach_id = ? AND student_id = ?", coachID, targetID).First(&link).Error == nil
}

// requireManageUser answers 403 and returns false when the caller may not act
// on the user. The reply is the same whether or not the user exists, so it
// can't be used to find out which ids are taken.
func requireManageUser(w http.ResponseWriter, r *http.Request, targetID uint) bool {
	if canManageUser(r, targetID) {
		return true
	}
	http.Error(w, `{"error":"Not authorized for this user"}`, http.StatusForbidden)
	return false
}

// requireManageCompetition does the same for a competition row: it must belong
// to the caller's club, or to someone the caller may manage (older rows have no
// club of their own).
func requireManageCompetition(w http.ResponseWriter, r *http.Request, compID uint) bool {
	if middleware.GetUserRoleFromContext(r) == "admin" {
		return true
	}

	var comp entity.Competition
	if database.Connector.First(&comp, compID).Error == nil {
		clubID := getCoachClubID(middleware.GetUserIDFromContext(r))
		if clubID != nil && comp.ClubID != nil && *clubID == *comp.ClubID {
			return true
		}
		if comp.UserID != 0 && canManageUser(r, comp.UserID) {
			return true
		}
	}
	http.Error(w, `{"error":"Not authorized for this competition"}`, http.StatusForbidden)
	return false
}

// requireClubForEvents guards the by-name-and-date event endpoints. They scope
// their query to one club, but only "if there is one", so a coach with no
// approved club used to match every club's events. An admin belongs to no club
// and must say which one (club_id) so a rename or delete can't reach the
// same-named event of another club.
func requireClubForEvents(w http.ResponseWriter, r *http.Request, clubID *uint) bool {
	if clubID != nil {
		return true
	}
	if middleware.GetUserRoleFromContext(r) == "admin" {
		http.Error(w, `{"error":"Say which club the event belongs to (club_id)"}`, http.StatusBadRequest)
		return false
	}
	http.Error(w, `{"error":"Coach is not associated with an approved club"}`, http.StatusForbidden)
	return false
}

// eventClub is the club an event request acts on: a coach's own club or, for an
// admin, the one named in the request.
func eventClub(r *http.Request, requested *uint) *uint {
	if middleware.GetUserRoleFromContext(r) == "admin" {
		return requested
	}
	return getCoachClubID(middleware.GetUserIDFromContext(r))
}

// adminClubFilter is the club an admin narrowed a list to with ?club_id=.
// ok is false for "all clubs" (no parameter, or not a number).
func adminClubFilter(r *http.Request) (clubID uint, ok bool) {
	if middleware.GetUserRoleFromContext(r) != "admin" {
		return 0, false
	}
	id, err := strconv.ParseUint(r.URL.Query().Get("club_id"), 10, 64)
	if err != nil || id == 0 {
		return 0, false
	}
	return uint(id), true
}
