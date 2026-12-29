package service

import (
	"errors"
	"sync"

	"github.com/alireza0/x-ui/database"
	"github.com/alireza0/x-ui/database/model"
	"github.com/alireza0/x-ui/logger"
	"github.com/alireza0/x-ui/util/password"
	"github.com/alireza0/x-ui/web/session"

	"gorm.io/gorm"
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
func (s *UserService) CheckUser(username string, given string) (*model.User, error) {
	db := database.GetDB()

	users := []model.User{}
	if err := db.Where("username = ?", username).Find(&users).Error; err != nil {
		logger.Warning("check user err:", err)
		return nil, err
	}
	if len(users) == 0 {
		password.Same(nobody(), given) // takes as long as for a name that exists
	}
	for i := range users {
		if !password.Same(users[i].Password, given) {
			continue
		}
		if !password.Current(users[i].Password) { // came over from 3x-ui
			if h, err := password.Hash(given); err == nil {
				_ = db.Model(&model.User{}).Where("id = ? AND password = ?", users[i].Id, users[i].Password).Update("password", h).Error
			}
		}
		return &users[i], nil
	}
	return nil, nil
}

// nobody is the hash of a password that nobody has.
var nobody = sync.OnceValue(func() string { h, _ := password.Hash(newToken()); return h })

// UpdateUser changes the login and ends every session: whoever got in with the
// old one is out.
func (s *UserService) UpdateUser(id int, username string, plain string) error {
	if username == "" {
		return errors.New("username can not be empty")
	} else if plain == "" {
		return errors.New("password can not be empty")
	}
	h, err := password.Hash(plain)
	if err != nil {
		return err
	}
	return writeTx(func(tx *gorm.DB) error {
		res := tx.Model(model.User{}).Where("id = ?", id).Updates(map[string]interface{}{"username": username, "password": h})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.New("this user is gone")
		}
		return session.EndAll(tx)
	})
}

// UpdateFirstUser is for the terminal.
func (s *UserService) UpdateFirstUser(username string, plain string) error {
	if username == "" {
		return errors.New("username can not be empty")
	} else if plain == "" {
		return errors.New("password can not be empty")
	}
	user, err := s.GetFirstUser()
	if database.IsNotFound(err) {
		user = &model.User{Username: username}
		err = database.GetDB().Create(user).Error
	}
	if err != nil {
		return err
	}
	return s.UpdateUser(user.Id, username, plain)
}
