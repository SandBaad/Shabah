package service

import (
	"crypto/subtle"
	"errors"
	"golang.org/x/crypto/bcrypt"
	"strings"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
)

type UserService struct{}

func (s *UserService) GetFirstUser() (*model.User, error) {
	db := database.GetDB()

	user := &model.User{}
	err := db.Model(model.User{}).
		First(user).
		Error
	if err != nil {
		return nil, err
	}
	return user, nil
}

// CheckUser gives nobody and no error for a wrong name or password. An error
// means the database did not answer, which says nothing about the password.
func (s *UserService) CheckUser(username string, password string) (*model.User, error) {
	db := database.GetDB()

	users := []model.User{}
	if err := db.Where("username = ?", username).Find(&users).Error; err != nil {
		logger.Warning("check user err:", err)
		return nil, err
	}
	for i := range users {
		if SamePassword(users[i].Password, password) {
			return &users[i], nil
		}
	}
	return nil, nil
}

// SamePassword compares a password with the stored one, which is a bcrypt hash
// if the login came over from 3x-ui.
func SamePassword(stored, password string) bool {
	if strings.HasPrefix(stored, "$2") && len(stored) == 60 {
		return bcrypt.CompareHashAndPassword([]byte(stored), []byte(password)) == nil
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(password)) == 1
}

func (s *UserService) UpdateUser(id int, username string, password string) error {
	db := database.GetDB()
	return db.Model(model.User{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{"username": username, "password": password}).
		Error
}

func (s *UserService) UpdateFirstUser(username string, password string) error {
	if username == "" {
		return errors.New("username can not be empty")
	} else if password == "" {
		return errors.New("password can not be empty")
	}
	db := database.GetDB()
	user := &model.User{}
	err := db.Model(model.User{}).First(user).Error
	if database.IsNotFound(err) {
		user.Username = username
		user.Password = password
		return db.Model(model.User{}).Create(user).Error
	} else if err != nil {
		return err
	}
	user.Username = username
	user.Password = password
	return db.Save(user).Error
}
