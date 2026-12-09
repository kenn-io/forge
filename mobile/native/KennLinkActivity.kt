package io.kenn.forge.mobile

import android.app.Activity
import android.content.Intent
import android.content.pm.CrossProfileApps
import android.os.Build
import android.os.Bundle
import android.os.UserManager

// Receives kenn:// links and opens them in MainActivity. An app in a work
// profile, such as a work Slack, can only open links in that profile, and the
// saved Forge connection usually lives in the personal profile. So when Android
// allows this app to connect across profiles (the profile admin allowlists it
// and the user turns on Connected work & personal apps), the work-profile copy
// hands the link to the personal copy. Otherwise the link opens in this copy.
class KennLinkActivity : Activity() {
  override fun onCreate(savedInstanceState: Bundle?) {
    super.onCreate(savedInstanceState)
    val data = intent.data
    if (data != null) {
      // Only the link crosses; extras from the sending app are dropped.
      val link = Intent(Intent.ACTION_VIEW, data, this, MainActivity::class.java)
      if (!openInPersonalProfile(link)) startActivity(link)
    }
    finish()
  }

  private fun openInPersonalProfile(link: Intent): Boolean {
    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) return false
    if (!getSystemService(UserManager::class.java).isManagedProfile) return false
    val apps = getSystemService(CrossProfileApps::class.java)
    if (!apps.canInteractAcrossProfiles()) return false
    // The personal profile is the profile group's parent. Android 15 can name
    // it; before that, forward only when it is the one other profile with Forge.
    val targets = apps.targetUserProfiles
    val personal =
      if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.VANILLA_ICE_CREAM) {
        targets.firstOrNull { !apps.isProfile(it) }
      } else {
        targets.singleOrNull()
      } ?: return false
    apps.startActivity(link, personal, this)
    return true
  }
}
