package node

import (
	"github.com/InazumaV/V2bX/api/panel"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) reportUserTrafficTask() (err error) {
	userTraffic, _ := c.server.GetUserTrafficSlice(c.tag, true)
	if c.traffic != nil {
		for i := range userTraffic {
			c.traffic.Add(userTraffic[i].UUID, userTraffic[i].Upload+userTraffic[i].Download)
		}
	}
	if len(userTraffic) > 0 {
		err = c.apiClient.ReportUserTraffic(userTraffic)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Info("Report user traffic failed")
		} else {
			log.WithField("tag", c.tag).Infof("Report %d users traffic", len(userTraffic))
			log.WithField("tag", c.tag).Debugf("User traffic: %+v", userTraffic)
		}
	}

	limiterInfo := c.limiter.Load()
	if limiterInfo == nil {
		return nil
	}
	if onlineDevice, err := limiterInfo.GetOnlineDevice(); err != nil {
		log.Print(err)
	} else if len(*onlineDevice) > 0 {
		// Only report user has traffic > 100kb to allow ping test
		minTraffic := int64(c.Options.DeviceOnlineMinTraffic * 1000)
		nocountUID := make(map[int]struct{})
		for _, traffic := range userTraffic {
			if traffic.Upload+traffic.Download < minTraffic {
				nocountUID[traffic.UID] = struct{}{}
			}
		}

		data := make(map[int][]string)
		reportedCount := 0
		for _, online := range *onlineDevice {
			if _, ok := nocountUID[online.UID]; !ok {
				data[online.UID] = append(data[online.UID], online.IP)
				reportedCount++
			}
		}

		if err = c.apiClient.ReportNodeOnlineUsers(&data); err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Info("Report online users failed")
		} else {
			log.WithField("tag", c.tag).Infof("Total %d online users, %d Reported", len(*onlineDevice), reportedCount)
			log.WithField("tag", c.tag).Debugf("Online users: %+v", data)
		}
	}

	userTraffic = nil
	return nil
}

type userCompareKey struct {
	uuid        string
	speedLimit  int
	deviceLimit int
}

func compareUserList(old, new []panel.UserInfo) (deleted, added []panel.UserInfo) {
	oldMap := make(map[userCompareKey]int, len(old))
	for i := range old {
		key := userCompareKey{
			uuid:        old[i].Uuid,
			speedLimit:  old[i].SpeedLimit,
			deviceLimit: old[i].DeviceLimit,
		}
		oldMap[key] = i
	}

	for i := range new {
		key := userCompareKey{
			uuid:        new[i].Uuid,
			speedLimit:  new[i].SpeedLimit,
			deviceLimit: new[i].DeviceLimit,
		}
		if _, exists := oldMap[key]; !exists {
			added = append(added, new[i])
		} else {
			delete(oldMap, key)
		}
	}

	if len(oldMap) > 0 {
		deleted = make([]panel.UserInfo, 0, len(oldMap))
		for _, index := range oldMap {
			deleted = append(deleted, old[index])
		}
	}

	return deleted, added
}
