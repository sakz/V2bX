package node

import (
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/common/task"
	vCore "github.com/InazumaV/V2bX/core"
	"github.com/InazumaV/V2bX/limiter"
	log "github.com/sirupsen/logrus"
)

func (c *Controller) startTasks(node *panel.NodeInfo) {
	if c.LimitConfig.EnableDynamicSpeedLimit {
		if c.LimitConfig.DynamicSpeedLimitConfig.Valid() {
			c.traffic = newTrafficWindow()
		} else {
			log.WithField("tag", c.tag).Error("Invalid dynamic speed limit config, dynamic speed limit disabled")
		}
	}
	// fetch node info task
	c.nodeInfoMonitorPeriodic = &task.Task{
		Interval: node.PullInterval,
		Execute:  c.nodeInfoMonitor,
	}
	// fetch user list task
	c.userReportPeriodic = &task.Task{
		Interval: node.PushInterval,
		Execute:  c.reportUserTrafficTask,
	}
	log.WithField("tag", c.tag).Info("Start monitor node status")
	// delay to start nodeInfoMonitor
	_ = c.nodeInfoMonitorPeriodic.Start(false)
	log.WithField("tag", c.tag).Info("Start report node status")
	_ = c.userReportPeriodic.Start(false)
	if node.Security == panel.Tls {
		switch c.CertConfig.CertMode {
		case "none", "", "file", "self":
		default:
			c.renewCertPeriodic = &task.Task{
				Interval: time.Hour * 24,
				Execute:  c.renewCertTask,
			}
			log.WithField("tag", c.tag).Info("Start renew cert")
			// delay to start renewCert
			_ = c.renewCertPeriodic.Start(true)
		}
	}
	if c.traffic != nil {
		cfg := c.LimitConfig.DynamicSpeedLimitConfig
		if window := (time.Duration(cfg.Periodic) * time.Second); window < node.PushInterval {
			// Traffic counters are only sampled when user traffic is reported,
			// so a window shorter than the report interval samples nothing in
			// between and each non-empty window holds a full report interval
			// of traffic.
			log.WithFields(log.Fields{
				"tag":          c.tag,
				"periodic":     cfg.Periodic,
				"pushInterval": node.PushInterval.String(),
			}).Warn("Dynamic speed limit window is shorter than the traffic report interval; the traffic threshold effectively applies per report interval")
		}
		c.dynamicSpeedLimitPeriodic = &task.Task{
			Interval: time.Duration(cfg.Periodic) * time.Second,
			Execute:  c.SpeedChecker,
		}
		if err := c.dynamicSpeedLimitPeriodic.Start(false); err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Start dynamic speed limit failed")
		} else {
			log.WithFields(log.Fields{
				"tag":           c.tag,
				"periodic":      cfg.Periodic,
				"traffic_bytes": cfg.Traffic,
				"speed_mbps":    cfg.SpeedLimit,
				"expire_min":    cfg.ExpireTime,
			}).Info("Start dynamic speed limit")
		}
	}
}

func (c *Controller) nodeInfoMonitor() (err error) {
	// get node info
	newN, err := c.apiClient.GetNodeInfo()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": c.tag,
			"err": err,
		}).Error("Get node info failed")
		return nil
	}
	// get user info
	newU, err := c.apiClient.GetUserList()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": c.tag,
			"err": err,
		}).Error("Get user list failed")
		return nil
	}
	// get user alive
	newA, err := c.apiClient.GetUserAlive()
	if err != nil {
		log.WithFields(log.Fields{
			"tag": c.tag,
			"err": err,
		}).Error("Get alive list failed")
		return nil
	}
	if newN != nil {
		// Compile rules before touching the running node so a bad panel rule
		// keeps the current configuration serving instead of taking the node
		// offline until the next config change.
		rules, err := limiter.CompileRules(&newN.Rules)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Update Rule failed, keeping current node config")
			return nil
		}
		c.info = newN
		// nodeInfo changed
		if newU != nil {
			c.userList = newU
		}
		if c.traffic != nil {
			c.traffic.Reset()
		}
		// Remove old node
		log.WithField("tag", c.tag).Info("Node changed, reload")
		err = c.server.DelNode(c.tag)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Panic("Delete node failed")
			return nil
		}

		// Update limiter
		if len(c.Options.Name) == 0 {
			c.tag = c.buildNodeTag(newN)
			// Remove Old limiter
			limiter.DeleteLimiter(c.tag)
			// Add new Limiter
			l := limiter.AddLimiter(c.tag, &c.LimitConfig, c.userList, newA)
			c.limiter.Store(l)
		}
		l := c.limiter.Load()
		if l == nil {
			return nil
		}
		// update alive list
		if newA != nil {
			l.SetAliveList(newA)
		}
		// Update rule (already compiled before the node was taken down)
		l.SetRules(rules)

		// check cert
		if newN.Security == panel.Tls {
			err = c.requestCert()
			if err != nil {
				log.WithFields(log.Fields{
					"tag": c.tag,
					"err": err,
				}).Error("Request cert failed")
				return nil
			}
		}
		// add new node
		err = c.server.AddNode(c.tag, newN, c.Options)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Panic("Add node failed")
			return nil
		}
		_, err = c.server.AddUsers(&vCore.AddUsersParams{
			Tag:      c.tag,
			Users:    c.userList,
			NodeInfo: newN,
		})
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Add users failed")
			return nil
		}
		// Check interval
		if c.nodeInfoMonitorPeriodic.Interval != newN.PullInterval &&
			newN.PullInterval != 0 {
			c.nodeInfoMonitorPeriodic.Interval = newN.PullInterval
			c.nodeInfoMonitorPeriodic.Close()
			_ = c.nodeInfoMonitorPeriodic.Start(false)
		}
		if c.userReportPeriodic.Interval != newN.PushInterval &&
			newN.PushInterval != 0 {
			c.userReportPeriodic.Interval = newN.PushInterval
			c.userReportPeriodic.Close()
			_ = c.userReportPeriodic.Start(false)
		}
		log.WithField("tag", c.tag).Infof("Added %d new users", len(c.userList))
		// exit
		return nil
	}
	// update alive list
	if l := c.limiter.Load(); l != nil && newA != nil {
		l.SetAliveList(newA)
	}
	// node no changed, check users
	if len(newU) == 0 {
		return nil
	}
	deleted, added := compareUserList(c.userList, newU)
	if len(deleted) > 0 {
		// have deleted users
		err = c.server.DelUsers(deleted, c.tag, c.info)
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Delete users failed")
			return nil
		}
	}
	if len(added) > 0 {
		// have added users
		_, err = c.server.AddUsers(&vCore.AddUsersParams{
			Tag:      c.tag,
			NodeInfo: c.info,
			Users:    added,
		})
		if err != nil {
			log.WithFields(log.Fields{
				"tag": c.tag,
				"err": err,
			}).Error("Add users failed")
			return nil
		}
	}
	if len(added) > 0 || len(deleted) > 0 {
		// update Limiter
		if l := c.limiter.Load(); l != nil {
			l.UpdateUser(c.tag, added, deleted)
		}
		// clear traffic record
		if c.traffic != nil {
			for i := range deleted {
				c.traffic.Delete(deleted[i].Uuid)
			}
		}
	}
	c.userList = newU
	if len(added)+len(deleted) != 0 {
		log.WithField("tag", c.tag).
			Infof("%d user deleted, %d user added", len(deleted), len(added))
	}
	return nil
}

func (c *Controller) SpeedChecker() error {
	l := c.limiter.Load()
	if l == nil || c.traffic == nil {
		return nil
	}
	cfg := c.LimitConfig.DynamicSpeedLimitConfig
	if !cfg.Valid() {
		return nil
	}

	traffic := c.traffic.Swap()
	for uuid, n := range traffic {
		if n < cfg.Traffic {
			continue
		}
		err := l.UpdateDynamicSpeedLimit(l.Tag, uuid, cfg.SpeedLimit,
			time.Now().Add(time.Duration(cfg.ExpireTime)*time.Minute))
		if err != nil {
			log.WithFields(log.Fields{
				"tag":  l.Tag,
				"uuid": uuid,
				"err":  err,
			}).Debug("Update dynamic speed limit failed")
			continue
		}
		log.WithFields(log.Fields{
			"tag":        l.Tag,
			"uuid":       uuid,
			"traffic":    n,
			"speed_mbps": cfg.SpeedLimit,
			"expire_min": cfg.ExpireTime,
		}).Info("Dynamic speed limit applied")
	}
	return nil
}
